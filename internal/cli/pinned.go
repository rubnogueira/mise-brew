package cli

import (
	"os"
	"os/exec"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/mise"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// A pinned formula's mise entry carries the version it was pinned at
// ("brew:jq" = "1.7.1_1"). mise only pours a formula's current bottle, so on
// a machine without that keg mise-brew builds the pinned version itself,
// from the formula file of that version in the tap's history, and pins it.

// declaredPin is the version key is pinned at in the mise config, when that
// is not the formula's current version, and whether that keg is installed.
func declaredPin(key string, f *homebrew.Formula, files []string) (v string, installed bool) {
	if f == nil {
		return "", false
	}
	v = mise.DeclaredVersion(key, files)
	if v == "" || v == f.PkgVersion() || v == f.Versions.Stable {
		return "", false
	}
	return v, paths.IsDir(homebrew.KegPath(f.Name, v))
}

// installPinned builds name at version v from its formula's history, links
// it and records the pin.
func installPinned(f *homebrew.Formula, v string, bo buildOptions) bool {
	ui.Ohai("Searching repository history")
	h, err := findFormulaVersion(homebrew.QualifiedFormulaName(f), v)
	if err != nil {
		ui.Onoe("%s is pinned at %s: %v", f.Name, v, err)
		return false
	}
	ui.Ohai("Using the formula for %s %s (pinned) from revision %s", f.Name, h.f.PkgVersion(), h.rev[:min(len(h.rev), 10)])
	// the dependencies, receipt and caveats are the pinned version's
	name := f.Name
	prev, had := homebrew.FormulaCache[name]
	homebrew.FormulaCache[name] = h.f
	defer func() {
		if had {
			homebrew.FormulaCache[name] = prev
		} else {
			delete(homebrew.FormulaCache, name)
		}
	}()
	bo.source = h.file
	got, ok := buildFormula(h.f, bo)
	if !ok {
		return false
	}
	if err := homebrew.SetRecordLink(paths.PinnedDir(), name, got); err != nil {
		ui.Opoo("could not pin %s: %v", name, err)
	}
	return true
}

type pinnedRef struct {
	ref     pkgRef
	version string
}

// runSelf runs `brew args...` (this executable) as Homebrew's Bundle.brew does.
func runSelf(args ...string) int {
	self, err := os.Executable()
	if err != nil {
		ui.Onoe("%v", err)
		return 1
	}
	cmd := exec.Command(self, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return exitCode(cmd.Run())
}
