package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// `brew unbottled` (dev-cmd/unbottled.rb), from the formula API's bottles,
// requirements and dependencies.

var portableFormulae = map[string]bool{"portable-libffi": true, "portable-libxcrypt": true, "portable-libyaml": true,
	"portable-openssl": true, "portable-ruby": true, "portable-zlib": true}

func xcodeLatestFor(macos int, arm64 bool) string {
	switch macos {
	case 27:
		return "27.0"
	case 26:
		if arm64 {
			return "27.0"
		}
		return "26.6"
	case 15:
		return "26.3"
	case 14:
		return "16.2"
	case 13:
		return "15.2"
	case 12:
		return "14.2"
	case 11:
		return "13.2.1"
	}
	return strconv.Itoa(macos) + ".0"
}

func hasBottleFor(f *homebrew.Formula, tag string) bool {
	_, ok := f.Bottle.Stable.Files[tag]
	_, all := f.Bottle.Stable.Files["all"]
	return ok || all
}

func bold(color, s string) string { return ui.Paint(ui.ColorOut, "1;"+color, s) }

func cmdUnbottled(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if o.Has("eval-all") {
		ui.Odie("Calling `brew unbottled --eval-all` is disabled! Use the default trusted-tap behaviour instead.")
	}
	n := 0
	for _, k := range []string{"dependents", "total", "lost"} {
		if o.Has(k) {
			n++
		}
	}
	if n > 1 {
		ui.Odie("Options --dependents, --total and --lost are mutually exclusive.")
	}
	tag := homebrew.PlatformTag()
	if t, ok := o.Val("tag"); ok && t != "" {
		tag = strings.TrimPrefix(t, ":")
		os.Setenv("MISEBREW_BOTTLE_TAG", tag) // SimulateSystem: variations for that tag
		for k := range homebrew.FormulaCache {
			delete(homebrew.FormulaCache, k)
		}
	}
	homebrew.EnsureAPI()
	if o.Has("lost") {
		if len(o.Pos) > 0 {
			ui.Odie("Invalid usage: `brew unbottled --lost` cannot be used with formula arguments!")
		}
		if !homebrew.IsLocalTap("homebrew/core") {
			ui.Odie("Invalid usage: `brew unbottled --lost` requires `homebrew/core` to be tapped locally!")
		}
		unbottledLost(tag)
		return
	}
	linux := strings.HasSuffix(tag, "_linux")
	arch := "x86_64"
	if strings.HasPrefix(tag, "arm64_") {
		arch = "arm64"
	}
	macos := 0
	if !linux {
		macos = homebrew.MacosMajorFor(strings.TrimPrefix(tag, "arm64_"))
	}
	named := len(o.Pos) > 0
	useAll := !named && (o.Has("total") || o.Has("dependents"))
	if !named {
		ui.Ohai("Getting formulae...")
	}
	allFormulae := func() []*homebrew.Formula {
		var out []*homebrew.Formula
		for _, n := range homebrew.FormulaAPI.Names() {
			if f := homebrew.LookupFormula(n); f != nil {
				out = append(out, f)
			}
		}
		return out
	}
	var formulae, all []*homebrew.Formula
	installs := map[string]string{}
	sortNote := ""
	switch {
	case named:
		for _, n := range o.Pos {
			formulae = append(formulae, resolvePackage(n, o.withFlag("formula", "")).f)
		}
		all = formulae
	case o.Has("dependents"):
		formulae = allFormulae()
		all = formulae
		sortNote = " (sorted by number of dependents)"
	case useAll:
		formulae = allFormulae()
		all = formulae
	default:
		ui.Ohai("Getting analytics data...")
		if envSet("HOMEBREW_NO_GITHUB_API") || envSet("HOMEBREW_NO_ANALYTICS") {
			ui.Odie("Invalid usage: default sort by analytics data requires `$HOMEBREW_NO_GITHUB_API` and `$HOMEBREW_NO_ANALYTICS` to be unset.")
		}
		b, err := homebrew.HttpGet("https://formulae.brew.sh/api/analytics/install/90d.json", "")
		var data struct {
			Items []struct {
				Formula string `json:"formula"`
				Count   string `json:"count"`
			} `json:"items"`
		}
		if err != nil || json.Unmarshal(b, &data) != nil || len(data.Items) == 0 {
			ui.Odie("Invalid usage: default sort by analytics data requires `$HOMEBREW_NO_GITHUB_API` and `$HOMEBREW_NO_ANALYTICS` to be unset.")
		}
		for _, it := range data.Items {
			name := strings.Fields(it.Formula)[0]
			if strings.Contains(name, "/") || installs[name] != "" {
				continue
			}
			installs[name] = it.Count
			if f := homebrew.LookupFormula(name); f != nil {
				formulae = append(formulae, f)
			}
		}
		sortNote = " (sorted by installs in the last 90 days; top 10,000 only)"
		all = allFormulae()
	}
	keep := func(list []*homebrew.Formula) []*homebrew.Formula {
		var out []*homebrew.Formula
		for _, f := range list {
			if f == nil || portableFormulae[f.Name] || f.Deprecated || f.Disabled {
				continue
			}
			out = append(out, f)
		}
		return out
	}
	disabled := map[string]bool{}
	for _, f := range formulae {
		if f != nil && f.Disabled {
			disabled[f.Name] = true
		}
	}
	if named {
		// named formulae are reported even when disabled
		var out []*homebrew.Formula
		for _, f := range formulae {
			if f != nil && !portableFormulae[f.Name] {
				out = append(out, f)
			}
		}
		formulae = out
	} else {
		formulae = keep(formulae)
	}
	all = keep(all)
	ui.Ohai("Populating dependency tree...")
	depsOfF := map[string][]string{}
	uses := map[string]int{}
	for _, f := range all {
		deps := recursiveDeps(f, depFilter{build: true, test: false})
		depsOfF[f.Name] = deps
		for _, d := range deps {
			uses[homebrew.BaseName(d)]++
		}
	}
	for _, f := range formulae {
		if _, ok := depsOfF[f.Name]; !ok {
			depsOfF[f.Name] = recursiveDeps(f, depFilter{build: true})
		}
	}
	noun := ""
	counts := map[string]string{}
	if o.Has("dependents") {
		sort.SliceStable(formulae, func(i, j int) bool { return uses[formulae[i].Name] > uses[formulae[j].Name] })
		noun = "dependents"
		for _, f := range formulae {
			counts[f.Name] = strconv.Itoa(uses[f.Name])
		}
	} else if useAll {
		ui.Ohai("Unbottled :%s formulae", tag)
		un := 0
		for _, f := range formulae {
			if !hasBottleFor(f, tag) {
				un++
			}
		}
		fmt.Printf("%d/%d remaining.\n", un, len(formulae))
		return
	} else if !named {
		noun, counts = "installs", installs
	}
	ui.Ohai(":%s bottle status%s", tag, sortNote)
	anyFound := false
	for _, f := range formulae {
		name := strings.ToLower(f.Name)
		if disabled[f.Name] {
			if named {
				fmt.Printf("%s: formula disabled\n", bold("32", name))
			}
			continue
		}
		reqs := recursiveRequirements(f)
		has := func(n string) bool {
			for _, r := range reqs {
				if r.name == n {
					return true
				}
			}
			return false
		}
		if linux {
			if has("macos") || has("maximum_macos") {
				if named {
					fmt.Printf("%s: requires macOS\n", bold("31", name))
				}
				continue
			}
			wrongArch := false
			for _, r := range reqs {
				if r.name == "arch" && r.version != arch {
					wrongArch = true
				}
			}
			if wrongArch {
				if named {
					fmt.Printf("%s: doesn't support %s Linux\n", bold("31", name), arch)
				}
				continue
			}
		} else if has("linux") {
			if named {
				fmt.Printf("%s: requires Linux\n", bold("31", name))
			}
			continue
		} else {
			ok := true
			for _, r := range reqs {
				switch r.name {
				case "macos":
					if r.version != "" && macos < homebrew.MacosMajorFor(r.version) {
						ok = false
					}
				case "maximum_macos":
					if r.version != "" && macos > homebrew.MacosMajorFor(r.version) {
						ok = false
					}
				case "xcode":
					if r.version != "" && version.Compare(xcodeLatestFor(macos, arch == "arm64"), r.version) < 0 {
						ok = false
					}
				case "arch":
					if r.version != arch {
						ok = false
					}
				}
			}
			if !ok {
				if named {
					fmt.Printf("%s: doesn't support this macOS\n", bold("31", name))
				}
				continue
			}
		}
		if hasBottleFor(f, tag) {
			if named {
				fmt.Printf("%s: already bottled\n", bold("32", name))
			}
			continue
		}
		var missing []string
		for _, d := range depsOfF[f.Name] {
			if g := homebrew.LookupFormula(d); g != nil && !hasBottleFor(g, tag) {
				missing = append(missing, g.Name)
			}
		}
		count := ""
		if noun != "" {
			count = fmt.Sprintf(" (%s %s)", counts[f.Name], noun)
		}
		if len(missing) == 0 {
			fmt.Printf("%s%s: ready to bottle\n", bold("32", name), count)
			continue
		}
		anyFound = true
		fmt.Printf("%s%s: unbottled deps: %s\n", bold("33", name), count, strings.Join(missing, " "))
	}
	if !anyFound && !named {
		fmt.Println("No unbottled dependencies found!")
	}
}

type reqInfo struct{ name, version string }

// recursiveRequirements is Formula#recursive_requirements.
func recursiveRequirements(f *homebrew.Formula) []reqInfo {
	var out []reqInfo
	add := func(g *homebrew.Formula) {
		for _, r := range g.Requirements {
			v := ""
			if r.Version != nil {
				v = *r.Version
			}
			out = append(out, reqInfo{r.Name, v})
		}
	}
	add(f)
	for _, d := range recursiveDeps(f, depFilter{}) {
		if g := homebrew.LookupFormula(d); g != nil {
			add(g)
		}
	}
	return out
}

// unbottledLost is output_lost_bottles, on a local homebrew/core clone.
func unbottledLost(tag string) {
	ui.Ohai(":%s lost bottles", tag)
	frag := " +sha256.* " + tag + ": "
	cmd := exec.Command("git", "log", "--patch", "--no-ext-diff", "-G^"+frag, "--since=@{'1 week ago'}")
	cmd.Dir = homebrew.LocalTapPath("homebrew/core")
	out, err := cmd.Output()
	if err != nil {
		ui.Odie("%v", err)
	}
	shaRe := regexp.MustCompile(`^[+-]` + regexp.QuoteMeta(" ") + `+sha256.* ` + regexp.QuoteMeta(tag) + `: `)
	allRe := regexp.MustCompile(`^[+] +sha256.* all: `)
	processed := map[string]bool{}
	commit, formula := "", ""
	lost := 0
	for _, line := range strings.Split(string(out), "\n") {
		switch {
		case regexp.MustCompile(`^commit [0-9a-f]{40}$`).MatchString(line):
			if commit != "" && formula != "" && lost > 0 && !processed[formula] {
				fmt.Printf("%s: bottle lost for %s\n", commit, formula)
			}
			processed[formula] = true
			commit = strings.Fields(line)[1]
			formula = ""
		case strings.HasPrefix(line, "diff --git a/Formula/"):
			parts := strings.Split(line, "/")
			formula = strings.TrimSuffix(parts[len(parts)-1], ".rb")
			lost = 0
		case shaRe.MatchString(line):
			if processed[formula] {
				continue
			}
			if line[0] == '+' {
				lost--
			} else {
				lost++
			}
		case allRe.MatchString(line):
			lost--
		}
	}
	if commit != "" && formula != "" && lost > 0 && !processed[formula] {
		fmt.Printf("%s: bottle lost for %s\n", commit, formula)
	}
}
