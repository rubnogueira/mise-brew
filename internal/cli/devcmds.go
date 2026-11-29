package cli

import (
	"embed"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// Developer commands that work on local files: `brew extract` and
// `brew tap-new` (dev-cmd/extract.rb, dev-cmd/tap-new.rb).

//go:embed hbtemplates/*.yml
var hbTemplates embed.FS

func isCoreTap(t string) bool { return t == "homebrew/core" }
func isCaskTap(t string) bool { return t == "homebrew/cask" }

// tapArg is a <user>/<repo> argument, lowercased, with homebrew- dropped.
func tapArg(a string) string {
	parts := strings.Split(strings.ToLower(a), "/")
	if len(parts) != 2 || !homebrew.ValidName(parts[0]) || !homebrew.ValidName(strings.TrimPrefix(parts[1], "homebrew-")) {
		ui.Odie("Invalid tap name: '%s'", a)
	}
	return parts[0] + "/" + strings.TrimPrefix(parts[1], "homebrew-")
}

// ensureLocalTap clones tap into Library/Taps, as Tap#install does, when it
// isn't there yet.
func ensureLocalTap(tap string) {
	if homebrew.IsLocalTap(tap) {
		return
	}
	dir := homebrew.LocalTapPath(tap)
	owner, repo := homebrew.TapRepo(tap)
	if owner == "" {
		ui.Odie("Tap %s is not installed and has no GitHub remote to clone.", tap)
	}
	ui.Ohai("Tapping %s", tap)
	_ = os.MkdirAll(filepath.Dir(dir), 0o755)
	cmd := exec.Command("git", "clone", "--origin=origin", "--template=", "--config", "core.fsmonitor=false",
		fmt.Sprintf("https://github.com/%s/%s", owner, repo), dir)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(dir)
		ui.Odie("Failure while executing; `git clone https://github.com/%s/%s %s` exited with %d.", owner, repo, dir, exitCode(err))
	}
	delete(homebrew.TapIndexCache, tap)
}

// bottleBlockRe is extract's BOTTLE_BLOCK_REGEX.
var bottleBlockRe = regexp.MustCompile(`(?s)  bottle (?:do.+?end|:[a-z]+)\n\n`)

// localPatchRe finds `patch do … file "…"` (LocalPatch) paths.
var localPatchRe = regexp.MustCompile(`(?m)^\s+file\s+["']([^"']+)["']`)

func cmdExtract(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if len(o.Pos) != 2 {
		ui.Odie("Invalid usage: This command requires exactly 2 named arguments.")
	}
	name := strings.ToLower(o.Pos[0])
	sourceTap := "homebrew/core"
	if strings.Count(name, "/") == 2 {
		i := strings.LastIndex(name, "/")
		sourceTap, name = tapArg(name[:i]), name[i+1:]
	}
	dest := tapArg(o.Pos[1])
	if !envSet("HOMEBREW_DEVELOPER") {
		switch {
		case isCoreTap(dest):
			ui.Odie("Cannot extract formula to homebrew/core!")
		case isCaskTap(dest):
			ui.Odie("Cannot extract formula to homebrew/cask!")
		case dest == sourceTap:
			ui.Odie("Cannot extract formula to the same tap!")
		}
	}
	full := name
	if !isCoreTap(sourceTap) {
		full = sourceTap + "/" + name
	}
	cur := homebrew.LookupFormula(full)
	if cur == nil {
		ui.Odie("No available formula with the name \"%s\".", full)
	}
	ensureLocalTap(dest)
	src := formulaSourceRef(cur)
	if rev, ok := o.Val("git-revision"); ok {
		src.ref = rev
	}
	want, _ := o.Val("version")
	ui.Ohai("Searching repository history")
	h, err := searchHistory(historyOf(sourceTap, src), sourceTap, cur.Name, want)
	if err != nil {
		ui.Odie("%v", err)
	}
	v := want
	if v == "" {
		v = h.f.Versions.Stable
	}
	// FooAT123 in Foo@1.2.3.rb: the version's digits with dots between
	vs := regexp.MustCompile(`\D+`).ReplaceAllString(regexp.MustCompile(`^\D*(.+?)\D*$`).ReplaceAllString(v, "$1"), ".")
	base := regexp.MustCompile(`(?i)\b@.*\z`).ReplaceAllString(cur.Name, "")
	result := string(h.contents)
	result = strings.Replace(result, "class "+brewfile.FormulaClassName(cur.Name)+" < Formula",
		"class "+brewfile.FormulaClassName(base+"@"+vs)+" < Formula", 1)
	if loc := bottleBlockRe.FindStringIndex(result); loc != nil {
		result = result[:loc[0]] + result[loc[1]:]
	}
	destDir := homebrew.LocalTapPath(dest)
	path := filepath.Join(destDir, "Formula", base+"@"+vs+".rb")
	force := o.Has("force")
	if _, err := os.Stat(path); err == nil {
		if !force {
			ui.Odie("Destination formula already exists: %s\nTo overwrite it and continue anyways, run:\n  brew extract --force --version=%s %s %s", path, v, name, dest)
		}
		ui.Odebug("Overwriting existing formula at %s", path)
		_ = os.Remove(path)
	}
	ui.Ohai("Writing formula for %s at %s from revision %s to:", name, v, h.rev)
	fmt.Println(path)
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(result), 0o644); err != nil {
		ui.Odie("%v", err)
	}
	hist := historyOf(sourceTap, src)
	seen := map[string]bool{}
	for _, m := range localPatchRe.FindAllStringSubmatch(string(h.contents), -1) {
		pf := filepath.ToSlash(filepath.Clean(m[1]))
		if seen[pf] || strings.HasPrefix(pf, "../") || filepath.IsAbs(pf) {
			continue
		}
		seen[pf] = true
		_, contents, err := hist.file(pf, h.rev)
		if err != nil || len(contents) == 0 {
			ui.Odie("Could not find %s at revision %s!", pf, h.rev)
		}
		pp := filepath.Join(destDir, filepath.FromSlash(pf))
		if old, err := os.ReadFile(pp); err == nil {
			if string(old) == string(contents) {
				continue
			}
			if !force {
				ui.Odie("Destination patch already exists: %s\nTo overwrite it and continue anyways, run:\n  brew extract --force --version=%s %s %s", pp, v, name, dest)
			}
			ui.Odebug("Overwriting existing patch at %s", pp)
		}
		ui.Ohai("Writing %s from revision %s to:", pf, h.rev)
		fmt.Println(pp)
		_ = os.MkdirAll(filepath.Dir(pp), 0o755)
		_ = os.WriteFile(pp, contents, 0o644)
	}
	delete(homebrew.TapIndexCache, dest)
}

func cmdTapNew(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if len(o.Pos) != 1 {
		ui.Odie("Invalid usage: This command requires exactly 1 named argument.")
	}
	if _, ok := o.Val("pull-label"); ok {
		ui.Odie("Calling `brew tap-new --pull-label` is disabled! There is no replacement.")
	}
	branch := "main"
	if b, ok := o.Val("branch"); ok && b != "" {
		branch = b
	}
	tap := tapArg(o.Pos[0])
	if homebrew.IsLocalTap(tap) {
		ui.Odie("Tap is already installed!")
	}
	user, repo, _ := strings.Cut(tap, "/")
	titleize := func(s string) string { return strings.ToUpper(s[:1]) + s[1:] }
	ghPackages := o.Has("github-packages")
	rootURL := ""
	if ghPackages {
		rootURL = "https://ghcr.io/v2/" + strings.ToLower(user) + "/" + repo
	}
	dir := homebrew.LocalTapPath(tap)
	if err := os.MkdirAll(filepath.Join(dir, "Formula"), 0o755); err != nil {
		ui.Odie("%v", err)
	}
	write := func(name, content string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if _, err := os.Stat(p); err == nil {
			ui.Odie("%s already exists", p)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			ui.Odie("%v", err)
		}
	}
	write("README.md", fmt.Sprintf("# %s %s\n\n## How do I install these formulae?\n\n`brew install %s/<formula>`\n\n"+
		"Or `brew tap %s` and then `brew install <formula>`.\n\nOr, in a `brew bundle` `Brewfile`:\n\n```ruby\ntap \"%s\"\nbrew \"<formula>\"\n```\n\n"+
		"## Documentation\n\n`brew help`, `man brew` or check [Homebrew's documentation](https://docs.brew.sh).\n",
		titleize(user), titleize(repo), tap, tap, tap))
	write(".github/dependabot.yml", "version: 2\nupdates:\n  - package-ecosystem: github-actions\n    directory: \"/\"\n    schedule:\n      interval: weekly\n    groups:\n      github-actions:\n        patterns:\n          - \"*\"\n")
	hour, minute := rand.Intn(24), rand.Intn(12)*5
	for _, w := range [][2]string{{"tap-new-tests.yml", "tests.yml"}, {"tap-new-publish.yml", "publish.yml"}, {"tap-new-autobump.yml", "autobump.yml"}} {
		write(".github/workflows/"+w[1], renderWorkflowTemplate(w[0], branch, ghPackages, rootURL, hour, minute))
	}
	if !o.Has("no-git") {
		env := gitNameEmailEnv()
		git := func(a ...string) {
			cmd := exec.Command("git", a...)
			cmd.Dir, cmd.Env = dir, env
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			if err := cmd.Run(); err != nil {
				ui.Odie("Failure while executing; `git %s` exited with %d.", strings.Join(a, " "), exitCode(err))
			}
		}
		git("init", "--initial-branch="+branch)
		git("add", "--all")
		git("commit", "-m", "Create "+tap+" tap")
		git("branch", "-m", branch)
	}
	ui.Ohai("Created %s", tap)
	fmt.Printf("%s\n\nWhen a pull request making changes to a formula (or formulae) becomes green\n"+
		"(all checks passed), then you can publish the built bottles.\nTo do so, run `brew pr-pull` locally or run the `brew pr-pull`\n"+
		"workflow with the pull request number and, optionally, the pull\nrequest's expected head commit SHA.\n", dir)
}

// renderWorkflowTemplate is tap-new's render_workflow_template.
func renderWorkflowTemplate(filename, branch string, ghPackages bool, rootURL string, hour, minute int) string {
	b, _ := hbTemplates.ReadFile("hbtemplates/" + filename)
	w := string(b)
	w = strings.Replace(w, "name: tap-new tests template", "name: brew test-bot", 1)
	w = strings.Replace(w, "name: tap-new publish template", "name: brew pr-pull", 1)
	w = strings.Replace(w, "name: tap-new autobump template", "name: brew bump", 1)
	if filename == "tap-new-tests.yml" {
		w = strings.Replace(w, "on:\n  workflow_dispatch:\n", "on:\n  push:\n    branches:\n      - "+branch+"\n  pull_request:\n", 1)
	}
	w = strings.ReplaceAll(w, "this will be changed later and randomised by brew tap-new", fmt.Sprintf("Every day at %d:%d UTC", hour, minute))
	w = strings.ReplaceAll(w, `"1 1 1 1 1"`, fmt.Sprintf("%d %d * * *", minute, hour))
	w = strings.Replace(w, "    if: github.repository == ''\n", "", 1)
	w = strings.ReplaceAll(w, "TAP_NEW_BRANCH", branch)
	arg := ""
	if rootURL != "" {
		arg = " --root-url=" + rootURL
	}
	w = strings.ReplaceAll(w, "TAP_NEW_ROOT_URL_ARGUMENT", arg)
	if !ghPackages {
		w = regexp.MustCompile(`(?ms)^[ \t]*# tap-new-github-packages-start\n.*?^[ \t]*# tap-new-github-packages-end\n`).ReplaceAllString(w, "")
	}
	return regexp.MustCompile(`(?m)^[ \t]*# tap-new-github-packages-(?:start|end)\n`).ReplaceAllString(w, "")
}

// gitNameEmailEnv is Utils::Git.set_name_email!: HOMEBREW_GIT_NAME/EMAIL
// (and the committer variants) as git's author and committer.
func gitNameEmailEnv() []string {
	env := os.Environ()
	set := func(k, v string) { env = mergeEnv(env, [][2]string{{k, v}}) }
	if n := os.Getenv("HOMEBREW_GIT_NAME"); n != "" {
		set("GIT_AUTHOR_NAME", n)
		set("GIT_COMMITTER_NAME", n)
	}
	if n := os.Getenv("HOMEBREW_GIT_COMMITTER_NAME"); n != "" {
		set("GIT_COMMITTER_NAME", n)
	}
	if e := os.Getenv("HOMEBREW_GIT_EMAIL"); e != "" {
		set("GIT_AUTHOR_EMAIL", e)
		set("GIT_COMMITTER_EMAIL", e)
	}
	if e := os.Getenv("HOMEBREW_GIT_COMMITTER_EMAIL"); e != "" {
		set("GIT_COMMITTER_EMAIL", e)
	}
	return env
}
