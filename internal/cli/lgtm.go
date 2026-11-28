package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew lgtm` (dev-cmd/lgtm.rb). Its `brew typecheck` and `brew style` steps
// (and, outside a tap, `brew tests`) run Sorbet, RuboCop and Homebrew's RSpec
// suite, which need Homebrew's Ruby; those steps are reported as skipped and
// the audit and test steps run as usual.

// runBrewOrDie is Utils::BrewCommand.run! (SystemCommand.safe_system).
func runBrewOrDie(args ...string) {
	if code := runSelf(args...); code != 0 {
		ui.Odie("Failure while executing; `%s %s` exited with %d.", brewFile(), strings.Join(args, " "), code)
	}
}

func brewFile() string {
	if p, err := os.Executable(); err == nil {
		return p
	}
	return "brew"
}

// tapFormulaFileRe is Tap#formula_file_regex.
func tapFormulaFileRe(dir string) *regexp.Regexp {
	switch {
	case paths.IsDir(filepath.Join(dir, "Formula")):
		return regexp.MustCompile(`^Formula/(?:[^/]+/)*[^/]+\.rb$`)
	case paths.IsDir(filepath.Join(dir, "HomebrewFormula")):
		return regexp.MustCompile(`^HomebrewFormula/(?:[^/]+/)*[^/]+\.rb$`)
	}
	return regexp.MustCompile(`^[^/]+\.rb$`)
}

var tapCaskFileRe = regexp.MustCompile(`^Casks/(?:[^/]+/)*[^/]+\.rb$`)

func gitLines(dir string, args ...string) []string {
	out, _ := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// examineGitOrigin is Diagnostic::Checks#examine_git_origin.
func examineGitOrigin(dir, desired string) string {
	if !paths.IsDir(filepath.Join(dir, ".git")) {
		return ""
	}
	same := func(u string) bool {
		norm := func(s string) string {
			s = strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(s), "/"), ".git")
			s = strings.Replace(s, "git@github.com:", "https://github.com/", 1)
			return s
		}
		return norm(u) == norm(desired)
	}
	out, _ := exec.Command("git", "-C", dir, "config", "--get", "remote.origin.url").Output()
	current := strings.TrimSpace(string(out))
	if current != "" && same(current) {
		return ""
	}
	if current == "" {
		return fmt.Sprintf("Missing %s git origin remote.\n\nWithout a correctly configured origin, Homebrew won't update properly.\n"+
			"You can solve this by adding the remote:\n  git -C \"%s\" remote add origin %s\n", desired, dir, desired)
	}
	for _, l := range gitLines(dir, "remote", "-v") {
		f := strings.Fields(l)
		if len(f) == 3 && f[0] != "origin" && f[2] == "(fetch)" && same(f[1]) {
			return fmt.Sprintf("The current git origin is:\n  %s\nbut the `%s` remote is:\n  %s\n\n"+
				"With a non-standard origin, Homebrew won't update properly\nand `--changed` options compare against the wrong branch.\n"+
				"You can solve this by renaming the remotes:\n  git -C \"%s\" remote rename origin fork\n  git -C \"%s\" remote rename %s origin\n",
				current, f[0], f[1], dir, dir, f[0])
		}
	}
	return fmt.Sprintf("The current git origin is:\n  %s\n\nWith a non-standard origin, Homebrew won't update properly.\n"+
		"You can solve this by setting the origin remote:\n  git -C \"%s\" remote set-url origin %s\n", current, dir, desired)
}

func cmdLgtm(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if len(o.Pos) > 0 {
		ui.Odie("Invalid usage: This command does not take named arguments.")
	}
	online := o.Has("online")
	wd, _ := os.Getwd()
	tap := tapFromPath(wd)
	if tap != "" {
		dir := homebrew.LocalTapPath(tap)
		desired := ""
		switch {
		case tap == "homebrew/core":
			desired = "https://github.com/Homebrew/homebrew-core"
			if v := os.Getenv("HOMEBREW_CORE_GIT_REMOTE"); v != "" {
				desired = v
			}
		case homebrew.OfficialTap(tap):
			owner, repo := homebrew.TapRepo(tap)
			desired = "https://github.com/" + owner + "/" + repo
		}
		if desired != "" {
			if f := examineGitOrigin(dir, desired); f != "" {
				ui.Opoo("%s", strings.TrimRight(f, "\n"))
			}
		}
	}

	typecheck := "brew typecheck"
	if tap != "" {
		typecheck += " " + tap
	}
	for _, step := range []string{typecheck, "brew style --changed --fix"} {
		ui.Ohai("%s", step)
		ui.Opoo("Skipping `%s`: it runs Homebrew's Ruby tooling, which mise-brew replaces with mise.", step)
		fmt.Println()
	}

	if tap == "" {
		a := []string{"--changed"}
		if online {
			a = append(a, "--online")
		}
		ui.Ohai("brew tests %s", strings.Join(a, " "))
		ui.Odie("`brew tests` runs Homebrew's Ruby test suite, which mise-brew replaces with mise.")
	}

	dir := homebrew.LocalTapPath(tap)
	formulaRe := tapFormulaFileRe(dir)
	added := gitLines(dir, "diff", "--name-only", "--no-relative", "--diff-filter=A", "main")
	var changedF, newF, changedC, newC []string
	changedArgs := []string{"--strict"}
	if online {
		changedArgs = append(changedArgs, "--online")
	}
	newArgs := []string{"--strict"}
	if online {
		newArgs = []string{"--new"}
	}
	for _, file := range gitLines(dir, "diff", "--name-only", "--no-relative", "--diff-filter=AMR", "main") {
		name := tap + "/" + strings.TrimSuffix(filepath.Base(file), ".rb")
		isNew := contains(added, file)
		switch {
		case formulaRe.MatchString(file):
			if isNew {
				newF = append(newF, name)
			} else {
				changedF = append(changedF, name)
			}
		case tapCaskFileRe.MatchString(file):
			if isNew {
				newC = append(newC, name)
			} else {
				changedC = append(changedC, name)
			}
		}
	}
	for _, f := range gitLines(dir, "ls-files", "--others", "--exclude-standard", "--full-name") {
		if formulaRe.MatchString(f) || tapCaskFileRe.MatchString(f) {
			ui.Opoo("Untracked formula or cask files are not checked by `brew lgtm`; stage or commit them first.")
			break
		}
	}
	if !online && len(newF)+len(newC) > 0 {
		ui.Opoo("New formulae or casks were detected. Run `brew lgtm --online` to include `brew audit --new` checks.")
	}
	audit := func(auditArgs []string, kind string, names []string) {
		if len(names) == 0 {
			return
		}
		a := append(append(append([]string{"audit"}, auditArgs...), "--skip-style", kind), names...)
		ui.Ohai("brew %s", strings.Join(a, " "))
		runBrewOrDie(a...)
		fmt.Println()
	}
	audit(changedArgs, "--formula", changedF)
	audit(newArgs, "--formula", newF)
	audit(changedArgs, "--cask", changedC)
	audit(newArgs, "--cask", newC)

	var toTest []string
	for _, n := range append(append([]string{}, changedF...), newF...) {
		f := homebrew.LookupFormula(n)
		if f != nil && homebrew.CurrentVersion(f.Name) == f.PkgVersion() {
			toTest = append(toTest, n)
			continue
		}
		ui.Opoo("Skipping `brew test %s`; the latest version is not installed.", n)
	}
	if len(toTest) == 0 {
		return
	}
	ui.Ohai("brew test %s", strings.Join(toTest, " "))
	runBrewOrDie(append([]string{"test"}, toTest...)...)
}
