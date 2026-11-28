package cli

import (
	"strconv"
	"sync"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// Tap formulae are described by evaluating their Ruby source with
// mise-brew's Formula DSL (internal/brewfile/formula_prelude.rb), the way
// Homebrew does, rather than by matching patterns in it.

var (
	evalMu      sync.Mutex
	evaluating  = map[string]bool{}
	evalVersion = func(name string) string {
		evalMu.Lock()
		busy := evaluating[name]
		evalMu.Unlock()
		if busy {
			return "" // Formula["x"] while x itself is being read
		}
		if f := homebrew.LookupFormula(name); f != nil {
			return f.Versions.Stable
		}
		return ""
	}
)

func init() {
	homebrew.EvalFormulaSource = func(src, tap, name, relPath string) ([]byte, error) {
		full := tap + "/" + name
		evalMu.Lock()
		evaluating[full], evaluating[name] = true, true
		evalMu.Unlock()
		defer func() {
			evalMu.Lock()
			delete(evaluating, full)
			delete(evaluating, name)
			evalMu.Unlock()
		}()
		out, incomplete, err := brewfile.EvalFormula([]byte(src), brewfile.FormulaOptions{
			Name: name, FullName: full, Tap: tap, Path: relPath, Platform: targetPlatform(), FormulaVersion: evalVersion,
		})
		if incomplete {
			ui.Odebug("%s: parts of the formula could not be evaluated", full)
		}
		return []byte(out), err
	}
	homebrew.EvalCaskSource = func(src, tap, token, relPath string) ([]byte, error) {
		full := tap + "/" + token
		out, incomplete, err := brewfile.EvalCask([]byte(src), brewfile.FormulaOptions{
			Name: token, FullName: full, Tap: tap, Path: relPath, Platform: targetPlatform(),
		})
		if incomplete {
			ui.Odebug("%s: parts of the cask could not be evaluated", full)
		}
		return []byte(out), err
	}
}

func targetPlatform() *brewfile.FormulaPlatform {
	goos, arch, macos := homebrew.TargetPlatform()
	plat := &brewfile.FormulaPlatform{OS: goos, Arch: arch}
	if goos == "macos" && macos > 0 {
		plat.MacOSVersion = strconv.Itoa(macos)
	}
	return plat
}
