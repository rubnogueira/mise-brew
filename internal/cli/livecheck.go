package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew livecheck` (dev-cmd/livecheck.rb, livecheck/livecheck.rb's
// run_checks): each formula or cask's livecheck runs on mise-brew's
// interpreter (internal/brewfile/livecheck_runtime.rb); choosing packages
// and printing results happen here.

type lcPackage struct {
	cask      bool
	name      string // name or token
	full      string // fully-qualified
	tap       string
	f         *homebrew.Formula
	c         *homebrew.Cask
	ambiguous bool
}

func livecheckWatchlist() string {
	if v := os.Getenv("HOMEBREW_LIVECHECK_WATCHLIST"); v != "" {
		return expandHome(v)
	}
	return filepath.Join(homebrew.UserConfigHome(), "livecheck_watchlist.txt")
}

func lcFormula(f *homebrew.Formula) lcPackage {
	tap := f.Tap
	if tap == "" {
		tap = "homebrew/core"
	}
	full := f.Name
	if tap != "homebrew/core" {
		full = tap + "/" + f.Name
	}
	return lcPackage{name: f.Name, full: full, tap: tap, f: f}
}

func lcCask(c *homebrew.Cask) lcPackage {
	tap := c.Tap
	if tap == "" {
		tap = "homebrew/cask"
	}
	full := c.Token
	if tap != "homebrew/cask" {
		full = tap + "/" + c.Token
	}
	return lcPackage{cask: true, name: c.Token, full: full, tap: tap, c: c}
}

// tapAutobump is a tap's .github/autobump.txt (Tap#autobump).
func tapAutobump(tap string) map[string]bool {
	out := map[string]bool{}
	var data []byte
	if homebrew.IsLocalTap(tap) {
		data, _ = os.ReadFile(filepath.Join(homebrew.LocalTapPath(tap), ".github", "autobump.txt"))
	} else {
		owner, repo := "Homebrew", "homebrew-core"
		if tap == "homebrew/cask" {
			repo = "homebrew-cask"
		} else if tap != "homebrew/core" {
			owner, repo = homebrew.TapRepo(tap)
		}
		if owner != "" {
			if p, err := fetchSourceFile(sourceRef{owner, repo, ".github/autobump.txt", ""}); err == nil {
				data, _ = os.ReadFile(p)
			}
		}
	}
	for _, l := range strings.Split(string(data), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			out[l] = true
		}
	}
	return out
}

func cmdLivecheck(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if o.Has("eval-all") {
		ui.Odie("Calling `brew livecheck --eval-all` is disabled! Use the default trusted-tap behaviour instead.")
	}
	tapFlag, hasTap := o.Val("tap")
	for _, c := range [][2]string{{"tap", "installed"}, {"json", "debug"}, {"formula", "cask"}, {"formula", "extract-plist"}} {
		has := func(k string) bool {
			if k == "tap" {
				return hasTap
			}
			if k == "debug" {
				return ui.Debug
			}
			return o.Has(k) || o.Has(k+"e") || o.Has(k+"s")
		}
		if has(c[0]) && has(c[1]) {
			ui.Odie("Options --%s and --%s are mutually exclusive.", c[0], c[1])
		}
	}
	onlyF, onlyC := o.Has("formula", "formulae"), o.Has("cask", "casks")
	var pkgs []lcPackage
	switch {
	case hasTap:
		tap := tapArg(tapFlag)
		ti := homebrew.LoadTapIndex(tap)
		if ti == nil {
			ui.Odie("No available tap %s.", tap)
		}
		if !onlyC {
			for n := range ti.Formulae {
				if f := homebrew.LookupFormula(tap + "/" + n); f != nil {
					pkgs = append(pkgs, lcFormula(f))
				}
			}
		}
		if !onlyF {
			for n := range ti.Casks {
				if c := homebrew.LookupTapCask(tap + "/" + n); c != nil {
					pkgs = append(pkgs, lcCask(c))
				}
			}
		}
	case o.Has("installed"):
		homebrew.EnsureAPI()
		if !onlyC {
			for _, n := range homebrew.InstalledFormulae() {
				if f := homebrew.LookupFormula(n); f != nil {
					pkgs = append(pkgs, lcFormula(f))
				}
			}
		}
		if !onlyF {
			for _, t := range homebrew.InstalledCasks() {
				if c := homebrew.LookupCask(t); c != nil {
					pkgs = append(pkgs, lcCask(c))
				}
			}
		}
	case len(o.Pos) > 0:
		for _, n := range o.Pos {
			ref := resolvePackage(n, o)
			if ref.f != nil {
				pkgs = append(pkgs, lcFormula(ref.f))
			} else if ref.c != nil {
				pkgs = append(pkgs, lcCask(ref.c))
			}
		}
	case paths.FileExists(livecheckWatchlist()):
		b, _ := os.ReadFile(livecheckWatchlist())
		homebrew.EnsureAPI()
		for _, l := range strings.Split(string(b), "\n") {
			if i := strings.Index(l, "#"); i >= 0 {
				l = l[:i]
			}
			if l = strings.TrimSpace(l); l == "" {
				continue
			}
			if !onlyC {
				if f := homebrew.LookupFormula(l); f != nil {
					pkgs = append(pkgs, lcFormula(f))
					continue
				}
			}
			if !onlyF {
				if c := homebrew.LookupCask(l); c != nil {
					pkgs = append(pkgs, lcCask(c))
				}
			}
		}
	default:
		homebrew.EnsureAPI()
		if !onlyC {
			for _, n := range homebrew.FormulaAPI.Names() {
				if f := homebrew.LookupFormula(n); f != nil {
					pkgs = append(pkgs, lcFormula(f))
				}
			}
		}
		if !onlyF {
			for _, n := range homebrew.CaskAPI.Names() {
				if c := homebrew.LookupCask(n); c != nil {
					pkgs = append(pkgs, lcCask(c))
				}
			}
		}
	}
	skippedAutobump := false
	if !o.Has("autobump") && !envSet("HOMEBREW_LIVECHECK_AUTOBUMP") {
		lists := map[string]map[string]bool{}
		var keep []lcPackage
		for _, p := range pkgs {
			if lists[p.tap] == nil {
				lists[p.tap] = tapAutobump(p.tap)
			}
			if lists[p.tap][p.name] {
				ui.Odebug("Skipping %s as it is autobumped in %s.", p.name, p.tap)
				skippedAutobump = true
				continue
			}
			keep = append(keep, p)
		}
		pkgs = keep
	}
	sort.SliceStable(pkgs, func(i, j int) bool { return pkgs[i].name < pkgs[j].name })
	if len(pkgs) == 0 {
		if !skippedAutobump {
			ui.Odie("Invalid usage: No formulae or casks to check.")
		}
		return
	}
	fullName := o.Has("full-name")
	handleConflict := !onlyF && !onlyC
	// ambiguous_packages: the same name for a formula and a cask
	counts := map[string]int{}
	for _, p := range pkgs {
		counts[p.name]++
	}
	for i := range pkgs {
		pkgs[i].ambiguous = handleConflict && counts[pkgs[i].name] > 1
	}
	jsonOut := o.Has("json")
	lo := brewfile.LivecheckOptions{FullName: fullName, CheckResources: o.Has("resources", "r"), JSON: jsonOut,
		NewerOnly: o.Has("newer-only"), ExtractPlist: o.Has("extract-plist") || len(pkgs) == 1, Debug: ui.Debug,
		Quiet: ui.Quiet, Verbose: ui.Verbose}
	var results []json.RawMessage
	anyNewer, failed := false, false
	for i, p := range pkgs {
		if ui.Debug && !jsonOut {
			if i > 0 {
				fmt.Print("\n----------\n\n")
			}
		}
		plo := lo
		plo.FullName = fullName || (p.ambiguous && !p.cask)
		out, f, err := runLivecheckPackage(p, plo)
		if f {
			failed = true
		}
		if err != nil {
			failed = true
			if ui.Quiet {
				continue
			}
			if jsonOut {
				b, _ := json.Marshal(map[string]any{map[bool]string{true: "cask", false: "formula"}[p.cask]: lcName(p, plo.FullName),
					"status": "error", "messages": []string{err.Error()}, "meta": map[string]any{"livecheck_defined": false}})
				results = append(results, b)
				continue
			}
			ui.Onoe("%s: %v", lcDisplay(p, plo.FullName), err)
			continue
		}
		if out == "null" || out == "" {
			continue
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(out), &m)
		if e, ok := m["misebrew_error"].(string); ok {
			ui.Onoe("%s: %s", lcDisplay(p, plo.FullName), e)
			if rs, ok := m["misebrew_resources"].([]any); ok {
				printLivecheckResources(rs, ui.Verbose)
			}
			continue
		}
		if s, ok := m["misebrew_print_skip"].(map[string]any); ok {
			printLivecheckSkip(s)
			continue
		}
		if _, ok := m["version"]; ok {
			anyNewer = true
		}
		if jsonOut {
			results = append(results, json.RawMessage(out))
			continue
		}
		if _, ok := m["version"]; ok {
			printLivecheckLatest(m, ui.Verbose, p.ambiguous && p.cask)
			if rs, ok := m["resources"].([]any); ok {
				printLivecheckResources(rs, ui.Verbose)
			}
		} else if _, ok := m["status"]; ok {
			printLivecheckSkip(m)
		}
	}
	if lo.NewerOnly && !anyNewer && !ui.Debug && !jsonOut && !ui.Quiet {
		fmt.Println("No newer upstream versions.")
	}
	if jsonOut {
		var buf bytes.Buffer
		buf.WriteString("[")
		for i, r := range results {
			if i > 0 {
				buf.WriteString(",")
			}
			buf.Write(r)
		}
		buf.WriteString("]")
		var pretty bytes.Buffer
		_ = json.Indent(&pretty, buf.Bytes(), "", "  ")
		fmt.Println(pretty.String())
	}
	if failed {
		ui.Exit(1)
	}
}

func lcName(p lcPackage, full bool) string {
	if full {
		return p.full
	}
	return p.name
}

func lcDisplay(p lcPackage, full bool) string {
	n := ui.Paint(ui.ColorErr, "34", lcName(p, full))
	if p.ambiguous && p.cask {
		n += " (cask)"
	}
	return n
}

func printLivecheckLatest(m map[string]any, verbose, ambiguousCask bool) {
	name, prefix := "", ""
	switch {
	case m["resource"] != nil:
		name, prefix = fmt.Sprint(m["resource"]), "  "
	case m["formula"] != nil:
		name = fmt.Sprint(m["formula"])
	default:
		name = fmt.Sprint(m["cask"])
	}
	s := prefix + ui.Paint(ui.ColorOut, "34", name)
	if ambiguousCask {
		s += " (cask)"
	}
	if meta, ok := m["meta"].(map[string]any); verbose && ok && meta["livecheck_defined"] == false {
		s += " (guessed)"
	}
	v, _ := m["version"].(map[string]any)
	cur, lat := fmt.Sprint(v["current"]), fmt.Sprint(v["latest"])
	if v["newer_than_upstream"] == true {
		cur = ui.Paint(ui.ColorOut, "31", cur)
	}
	if v["outdated"] == true {
		lat = ui.Paint(ui.ColorOut, "32", lat)
	}
	fmt.Printf("%s: %s ==> %s\n", s, cur, lat)
}

func printLivecheckSkip(m map[string]any) {
	var name string
	switch {
	case m["formula"] != nil:
		name = fmt.Sprint(m["formula"])
	case m["cask"] != nil:
		name = fmt.Sprint(m["cask"])
	case m["resource"] != nil:
		name = "  " + fmt.Sprint(m["resource"])
	default:
		return
	}
	n := ui.Paint(ui.ColorOut, "31", name)
	status := fmt.Sprint(m["status"])
	if msgs, ok := m["messages"].([]any); ok && len(msgs) > 0 {
		var parts []string
		for _, x := range msgs {
			parts = append(parts, fmt.Sprint(x))
		}
		if status == "skipped" {
			fmt.Printf("%s: skipped - %s\n", n, strings.Join(parts, "; "))
		} else {
			fmt.Printf("%s: %s\n", n, strings.Join(parts, "; "))
		}
	} else if status != "" && status != "<nil>" {
		fmt.Printf("%s: %s\n", n, status)
	}
}

func printLivecheckResources(rs []any, verbose bool) {
	for _, r := range rs {
		m, _ := r.(map[string]any)
		if m == nil {
			continue
		}
		if m["status"] != nil && m["messages"] != nil {
			printLivecheckSkip(m)
		} else {
			printLivecheckLatest(m, verbose, false)
		}
	}
}

// runLivecheckPackage evaluates the package's file and runs its check.
// livecheckPlatform overrides the platform packages are evaluated on
// (`brew bump` checks each architecture of a cask).
var livecheckPlatform *brewfile.FormulaPlatform

func lcTargetPlatform() *brewfile.FormulaPlatform {
	if livecheckPlatform != nil {
		return livecheckPlatform
	}
	return targetPlatform()
}

func runLivecheckPackage(p lcPackage, lo brewfile.LivecheckOptions) (string, bool, error) {
	var src string
	var err error
	var o brewfile.FormulaOptions
	var r brewfile.FormulaRun
	if p.cask {
		ref := sourceFor(p.full, Opts{flags: map[string]string{"cask": ""}})
		src, err = fetchSourceFile(ref)
		if err != nil {
			return "", false, err
		}
		o = brewfile.FormulaOptions{Name: p.name, FullName: p.full, Tap: p.tap, Path: src, Prefix: paths.BrewPrefix(),
			Cellar: paths.Cellar(), Repository: paths.BrewRepository(), Cache: paths.MiseBrewCacheDir(), Platform: lcTargetPlatform()}
		r = formulaRun(&homebrew.Formula{Name: p.name}, "livecheck", buildOptions{}, nil)
	} else {
		if src, err = formulaSource(p.f); err != nil {
			return "", false, err
		}
		o = formulaOptions(p.f, src)
		o.Platform = lcTargetPlatform()
		r = formulaRun(p.f, "livecheck", buildOptions{}, nil)
		if v := homebrew.CurrentVersion(p.name); strings.HasPrefix(v, "HEAD") {
			lo.HeadVersion = v
		}
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return "", false, err
	}
	if bytes.Contains(data, []byte("days:")) {
		lo.LastUpdated = formulaLastUpdated(p, src)
	}
	r.LivecheckSource = livecheckSource
	return brewfile.RunLivecheck(data, p.cask, o, r, lo)
}

// livecheckSource loads a formula or cask a livecheck block references.
func livecheckSource(kind, name string) (string, string, string, string, error) {
	if kind == "cask" {
		c := homebrew.LookupCask(name)
		if c == nil && strings.Count(name, "/") == 2 {
			c = homebrew.LookupTapCask(name)
		}
		if c == nil {
			return "", "", "", "", fmt.Errorf("No available cask with the name \"%s\".", name)
		}
		p := lcCask(c)
		path, err := fetchSourceFile(sourceFor(p.full, Opts{flags: map[string]string{"cask": ""}}))
		if err != nil {
			return "", "", "", "", err
		}
		b, err := os.ReadFile(path)
		return string(b), path, p.tap, p.full, err
	}
	f := homebrew.LookupFormula(name)
	if f == nil {
		return "", "", "", "", fmt.Errorf("No available formula with the name \"%s\".", name)
	}
	p := lcFormula(f)
	path, err := formulaSource(f)
	if err != nil {
		return "", "", "", "", err
	}
	b, err := os.ReadFile(path)
	return string(b), path, p.tap, p.full, err
}

// formulaLastUpdated is when the formula or cask file last changed (the
// throttle's interval), from a local clone or the GitHub API.
func formulaLastUpdated(p lcPackage, src string) int64 {
	if homebrew.IsLocalTap(p.tap) {
		dir := homebrew.LocalTapPath(p.tap)
		rel, _ := filepath.Rel(dir, src)
		out, err := exec.Command("git", "-C", dir, "log", "-1", "--format=%ct", "--", rel).Output()
		if err == nil {
			var ts int64
			fmt.Sscanf(strings.TrimSpace(string(out)), "%d", &ts)
			return ts
		}
		return 0
	}
	var ref sourceRef
	if p.cask {
		ref = sourceFor(p.full, Opts{flags: map[string]string{"cask": ""}})
	} else {
		ref = formulaSourceRef(p.f)
	}
	revs, err := fileCommits(ref, ref.path, 1)
	if err != nil || len(revs) == 0 {
		return 0
	}
	b, err := homebrew.HttpGet(fmt.Sprintf("https://api.github.com/repos/%s/%s/commits/%s", ref.owner, ref.repo, revs[0]), "application/vnd.github+json")
	if err != nil {
		return 0
	}
	var c struct {
		Commit struct {
			Committer struct {
				Date string `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	}
	if json.Unmarshal(b, &c) != nil {
		return 0
	}
	t, err := parseRFC3339(c.Commit.Committer.Date)
	if err != nil {
		return 0
	}
	return t
}

func parseRFC3339(s string) (int64, error) {
	t, err := timeParse(s)
	if err != nil {
		return 0, err
	}
	return t.Unix(), nil
}
