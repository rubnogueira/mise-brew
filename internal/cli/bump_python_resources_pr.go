package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew bump-python-resources-pr` (dev-cmd/bump-python-resources-pr.rb).

func vulnerableResourceURLs(f *homebrew.Formula, path string, packages []string) []string {
	d := describeFormulaFile(f, path)
	var out []string
	if d.Stable == nil {
		return nil
	}
	for _, r := range d.Stable.Resources {
		if contains(packages, normalizePythonPackage(r.Name)) && strings.HasPrefix(r.URL, "https://files.pythonhosted.org/") ||
			contains(packages, normalizePythonPackage(r.Name)) && strings.HasPrefix(r.URL, "http://files.pythonhosted.org/") {
			out = append(out, r.URL)
		}
	}
	return out
}

func cmdBumpPythonResourcesPR(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	raw, _ := o.Val("packages")
	if strings.TrimSpace(raw) == "" {
		ui.Odie("Invalid usage: `--packages` must name at least one vulnerable Python package.")
	}
	if len(o.Pos) != 1 {
		ui.Odie("Invalid usage: This command requires exactly 1 formula argument.")
	}
	var packages []string
	for _, p := range strings.Split(raw, ",") {
		if n := normalizePythonPackage(strings.TrimSpace(p)); n != "" && !contains(packages, n) {
			packages = append(packages, n)
		}
	}
	homebrew.EnsureAPI()
	ref := resolvePackage(o.Pos[0], o.withFlag("formula", ""))
	if ref.f == nil {
		ui.Odie("No available formula with the name \"%s\".", o.Pos[0])
	}
	res := bumpPythonResources(o, ref.f, packages)
	j, _ := json.Marshal(res)
	if out, ok := o.Val("output"); ok && out != "" {
		if err := os.WriteFile(out, append(j, '\n'), 0o644); err != nil {
			ui.Odie("%v", err)
		}
		return
	}
	fmt.Println(string(j))
}

func bumpPythonResources(o Opts, f *homebrew.Formula, packages []string) om {
	res := func(reason string, attempted, updated bool) om {
		return om{{"attempted", attempted}, {"updated", updated}, {"reason", reason}}
	}
	tap := f.Tap
	if tap == "" {
		tap = "homebrew/core"
	}
	path := formulaFileForEdit(f, false)
	d := describeFormulaFile(f, path)
	if d.Depr || d.Dis {
		return res("Skipped because formula is deprecated or disabled", false, false)
	}
	oldURLs := vulnerableResourceURLs(f, path, packages)
	if len(oldURLs) == 0 {
		return res("No matching vulnerable PyPI resources", false, false)
	}
	oldBytes, _ := os.ReadFile(path)
	keep := false
	defer func() {
		if !keep {
			_ = writeKeepingMode(path, oldBytes)
		}
	}()
	e := newRbEditor(string(oldBytes))
	next := strconv.Itoa(d.Rev + 1)
	if d.Rev == 0 {
		e.addStanza("revision", next, "")
	} else if err := e.replaceStanza("revision", next); err != nil {
		ui.Odie("%v", err)
	}
	if err := writeKeepingMode(path, []byte(e.process())); err != nil {
		ui.Odie("%v", err)
	}
	failed := 0
	func() {
		defer func() {
			if r := recover(); r != nil {
				if e, ok := r.(ui.ExitError); ok {
					failed = e.Code
					return
				}
				panic(r)
			}
		}()
		updatePythonResources(f, pyOptions{installDeps: o.Has("install-dependencies"), verbose: true})
	}()
	if failed != 0 {
		return res(fmt.Sprintf("`update_python_resources!` failed with status %d", failed), false, false)
	}
	newURLs := vulnerableResourceURLs(f, path, packages)
	var replaced []string
	for _, u := range oldURLs {
		if !contains(newURLs, u) {
			replaced = append(replaced, u)
		}
	}
	if len(replaced) == 0 {
		return res("No vulnerable resources were updated", false, false)
	}
	dir := homebrew.LocalTapPath(tap)
	repo := ""
	if homebrew.IsLocalTap(tap) {
		repo = tapRemoteRepository(dir)
	}
	if repo == "" {
		return res("Formula is not in a Git tap with a remote repository", false, false)
	}
	rel, _ := filepath.Rel(dir, path)
	dup := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(ui.ExitError); ok {
					dup = true
					return
				}
				panic(r)
			}
		}()
		ghCheckDuplicatePullRequests(f.Name, repo, rel, "open", "", false, homebrew.OfficialTap(tap), true)
	}()
	if dup {
		return res("Existing pull request for this formula", false, false)
	}
	commitMsg := f.Name + ": bump python resources"
	message, _ := o.Val("message")
	if strings.TrimSpace(message) == "" {
		message = "Created with `brew bump-python-resources-pr`."
	}
	branch, _ := o.Val("branch")
	if branch == "" {
		branch = fmt.Sprintf("bump-python-resources-%s-%d", f.Name, time.Now().Unix())
	}
	body := fmt.Sprintf("%s\n\nThe following resources have known vulnerabilities:\n\n```console\n%s\n```\n\nOf those, the following were replaced:\n\n```console\n%s\n```\n",
		message, strings.Join(oldURLs, "\n"), strings.Join(replaced, "\n"))
	dry := o.Has("dry-run")
	u := bumpCreatePR(bumpInfo{tap, branch, commitMsg, body, []bumpCommit{{path, string(oldBytes), commitMsg, nil}}},
		dry, o.Has("no-fork"), "", false)
	if dry {
		return res("Dry run", true, false)
	}
	keep = true
	if u == "" {
		u = "Pull request created"
	}
	return res(u, true, true)
}
