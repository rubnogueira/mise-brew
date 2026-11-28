package cli

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew ruby` and `brew irb` (dev-cmd/ruby.rb, dev-cmd/irb.rb) run on
// mise-brew's interpreter: formula_build.rb's runtime stands in for
// Homebrew's libraries, so Formula["x"] (or "x".f) and Pathname, ENV, Utils
// and the rest formula code uses are there; gems and Homebrew's own classes
// beyond those are not.

func scriptRuntime() (brewfile.FormulaOptions, brewfile.FormulaRun) {
	o := brewfile.FormulaOptions{
		Name: "main", Tap: "homebrew/core",
		Prefix: paths.BrewPrefix(), Cellar: paths.Cellar(), Repository: paths.BrewRepository(),
		Cache: paths.MiseBrewCacheDir(), Platform: targetPlatform(),
		FormulaVersion: func(name string) string {
			if g := homebrew.LookupFormula(name); g != nil {
				return g.Versions.Stable
			}
			return ""
		},
	}
	f := &homebrew.Formula{Name: "main"}
	r := formulaRun(f, "script", buildOptions{}, nil)
	r.Fetch = func(req brewfile.FetchRequest) (string, error) { return fetchResource("main", req) }
	return o, r
}

func cmdRuby(args []string) {
	var e, req string
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			rest = append(rest, args[i+1:]...)
			i = len(args)
		case a == "-e" && i+1 < len(args):
			e = args[i+1]
			i++
		case strings.HasPrefix(a, "-e="), strings.HasPrefix(a, "--e="):
			e = a[strings.Index(a, "=")+1:]
		case strings.HasPrefix(a, "-e") && len(a) > 2:
			e = a[2:]
		case a == "-r" && i+1 < len(args):
			req = args[i+1]
			i++
		case strings.HasPrefix(a, "-r="):
			req = a[3:]
		case strings.HasPrefix(a, "-r") && len(a) > 2:
			req = a[2:]
		case a == "-d" || a == "--debug":
			ui.Debug = true
		case a == "-v" || a == "--verbose":
			ui.Verbose = true
		default:
			rest = append(rest, a)
		}
	}
	code, file := e, "-e"
	if e == "" {
		if len(rest) == 0 {
			ui.Odie("Invalid usage: This command requires a file argument or `-e`.")
		}
		b, err := os.ReadFile(rest[0])
		if err != nil {
			ui.Odie("%v", err)
		}
		code, file, rest = string(b), rest[0], rest[1:]
	}
	if req != "" {
		code = "require " + rubyQuote(req) + "\n" + code
	}
	o, r := scriptRuntime()
	ui.Exit(brewfile.RunScript(code, file, rest, o, r))
}

func rubyQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "#", `\#`).Replace(s) + `"`
}

func cmdIrb(args []string) {
	o := parseArgs(args, nil, nil)
	if o.Has("pry") {
		ui.Odie("Calling `brew irb --pry` is disabled! Use the default IRB backend (Pry is largely unmaintained upstream) instead.")
	}
	if o.Has("examples") {
		os.Stdout.WriteString(`'v8'.f # => instance of the v8 formula
:hub.f.latest_version_installed?
:lua.f.methods - 1.methods
:mpd.f.recursive_dependencies.reject(&:installed?)

'vlc'.c # => instance of the vlc cask
:tsh.c.livecheck_defined?
`)
		return
	}
	ui.Ohai("Interactive Homebrew Shell")
	os.Stdout.WriteString("Example commands available with: `brew irb --examples`\n")
	hist := filepath.Join(paths.HomeDir(), ".brew_irb_history")
	record := func(line string) {
		if f, err := os.OpenFile(hist, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			f.WriteString(line + "\n")
			f.Close()
		}
	}
	so, r := scriptRuntime()
	ui.Exit(brewfile.REPL(os.Stdin, os.Stdout, so, r, record))
}
