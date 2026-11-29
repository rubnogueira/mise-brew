package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew trust` and `brew untrust` (cmd/trust.rb, cmd/untrust.rb).

func trustSelectedType(o Opts) string {
	n := 0
	typ := ""
	for _, t := range [][2]string{{"tap", "taps"}, {"formula", "formulae"}, {"cask", "casks"}, {"command", "commands"}} {
		if o.Has(t[0], t[1]) {
			typ = t[0]
			n++
		}
	}
	if n > 1 {
		ui.Odie("Options --tap, --formula, --cask and --command are mutually exclusive.")
	}
	return typ
}

// trustTarget is Trust.target: the type and the name to record.
func trustTarget(name, typ string, includeExisting bool) (string, string) {
	lower := strings.ToLower(name)
	remoteRef := strings.Contains(lower, "://") || strings.HasPrefix(lower, "git@")
	if typ == "" {
		if strings.Count(lower, "/") == 1 || remoteRef {
			typ = "tap"
		} else if strings.Count(lower, "/") == 2 {
			tap, item := lower[:strings.LastIndex(lower, "/")], lower[strings.LastIndex(lower, "/")+1:]
			var cands []string
			if ti := homebrew.LoadTapIndex(tap); ti != nil {
				if _, ok := ti.Formulae[item]; ok {
					cands = append(cands, "formula")
				}
				if _, ok := ti.Casks[item]; ok {
					cands = append(cands, "cask")
				}
			}
			if includeExisting {
				for _, t := range []string{"formula", "cask", "command"} {
					if homebrew.Trusted(t, lower) && !contains(cands, t) {
						cands = append(cands, t)
					}
				}
			}
			switch len(cands) {
			case 0:
				ui.Odie("No formula, cask or command found for %s.", name)
			case 1:
				typ = cands[0]
			default:
				ui.Odie("Ambiguous trust target %s. Use `--formula`, `--cask` or `--command`.", name)
			}
		} else {
			ui.Odie("Trust targets must be fully-qualified tap, formula, cask or command names.")
		}
	}
	if typ == "tap" {
		if remoteRef {
			return typ, lower
		}
		return typ, homebrew.TapReference(tapArg(lower))
	}
	if strings.Count(lower, "/") != 2 {
		noun := map[string]string{"formula": "Formulae", "cask": "Casks", "command": "Commands"}[typ]
		ui.Odie("%s must be fully-qualified as <user>/<tap>/<name>.", noun)
	}
	i := strings.LastIndex(lower, "/")
	tap, item := tapArg(lower[:i]), lower[i+1:]
	full := tap + "/" + item
	if includeExisting && containsStr(homebrew.TrustedEntries(typ), full) {
		return typ, full
	}
	return typ, homebrew.ItemTrustName(tap, item)
}

func containsStr(l []string, s string) bool { return contains(l, s) }

func trustPlural(t string) string {
	return map[string]string{"tap": "taps", "formula": "formulae", "cask": "casks", "command": "commands"}[t]
}

func cmdTrust(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	sel := trustSelectedType(o)
	types := homebrew.TrustTypes
	if sel != "" {
		types = []string{sel}
	}
	if v, ok := o.Val("json"); ok {
		if v != "v1" {
			ui.Odie("invalid JSON version: %s", v)
		}
		if len(o.Pos) > 0 {
			ui.Odie("`--json=v1` requires no named arguments.")
		}
		var out any
		if sel != "" {
			out = strsOrEmpty(homebrew.TrustedEntries(sel))
		} else {
			m := om{}
			for _, t := range types {
				m = append(m, kv{trustPlural(t), strsOrEmpty(homebrew.TrustedEntries(t))})
			}
			out = m
		}
		b, _ := json.Marshal(out)
		var pretty bytes.Buffer
		_ = json.Indent(&pretty, b, "", "  ")
		fmt.Println(pretty.String())
		return
	}
	if len(o.Pos) == 0 {
		fmt.Println("All official taps and commands are trusted.")
		printed := false
		for _, t := range types {
			vals := homebrew.TrustedEntries(t)
			if len(vals) == 0 {
				continue
			}
			fmt.Printf("Trusted %s:\n", trustPlural(t))
			for _, v := range vals {
				fmt.Println("  " + v)
			}
			printed = true
		}
		if !printed {
			fmt.Println("No trusted taps, formulae, casks or commands.")
		}
		return
	}
	for _, name := range o.Pos {
		typ, n := trustTarget(name, sel, false)
		if typ == "tap" && !strings.Contains(n, "://") && homebrew.OfficialTap(n) {
			fmt.Printf("Official tap %s is always trusted.\n", n)
			continue
		}
		added, err := homebrew.Trust(typ, n)
		if err != nil {
			ui.Odie("%v", err)
		}
		fmt.Printf("%s %s: %s\n", map[bool]string{true: "Trusted", false: "Already trusted"}[added], typ, n)
	}
}

func cmdUntrust(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	sel := trustSelectedType(o)
	if len(o.Pos) == 0 {
		types := homebrew.TrustTypes
		if sel != "" {
			types = []string{sel}
		}
		printed := false
		for _, t := range types {
			var vals []string
			for _, tap := range homebrew.UntrustedTaps() {
				switch t {
				case "tap":
					vals = append(vals, tap)
				case "formula", "cask":
					if ti := homebrew.LoadTapIndex(tap); ti != nil {
						m := ti.Formulae
						if t == "cask" {
							m = ti.Casks
						}
						for n := range m {
							if full := tap + "/" + n; !homebrew.Trusted(t, full) {
								vals = append(vals, full)
							}
						}
					}
				}
			}
			sort.Strings(vals)
			if len(vals) == 0 {
				continue
			}
			fmt.Printf("Untrusted %s:\n", trustPlural(t))
			for _, v := range vals {
				fmt.Println("  " + v)
			}
			printed = true
		}
		if !printed {
			fmt.Println("No untrusted taps, formulae, casks or commands.")
		}
		return
	}
	for _, name := range o.Pos {
		typ, n := trustTarget(name, sel, true)
		if typ == "tap" && !strings.Contains(n, "://") && homebrew.OfficialTap(n) {
			fmt.Printf("Official tap %s is always trusted.\n", n)
			continue
		}
		removed, err := homebrew.Untrust(typ, n)
		if err != nil {
			ui.Odie("%v", err)
		}
		if typ == "tap" {
			for _, it := range []string{"formula", "cask", "command"} {
				for _, e := range homebrew.TrustedEntries(it) {
					if strings.HasPrefix(e, n+"/") {
						if r, _ := homebrew.Untrust(it, e); r {
							removed = true
						}
					}
				}
			}
		}
		fmt.Printf("%s %s: %s\n", map[bool]string{true: "Untrusted", false: "Not trusted"}[removed], typ, n)
	}
}

// requireTrustedPackage stops the command when a tap formula or cask isn't
// trusted (Formulary's require_trusted_formula!).
func requireTrustedPackage(kind, tap, name string) {
	if tap == "" || tap == "homebrew/core" || tap == "homebrew/cask" {
		return
	}
	if err := homebrew.RequireTrusted(kind, tap, name, currentCmd, os.Args[1:]); err != nil {
		ui.Odie("%v", err)
	}
}

func init() {
	homebrew.TrustHook = func(typ, tap, name string) { requireTrustedPackage(typ, tap, name) }
}
