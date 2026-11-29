package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/mise"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

func defaultTapURL(tap string) string {
	parts := strings.SplitN(tap, "/", 2)
	if len(parts) != 2 {
		return ""
	}
	return "https://github.com/" + parts[0] + "/homebrew-" + strings.TrimPrefix(parts[1], "homebrew-")
}

func cmdTap(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if len(o.Pos) == 0 {
		taps := homebrew.ConfiguredTaps()
		var names []string
		for t := range taps {
			names = append(names, t)
		}
		sort.Strings(names)
		for _, t := range names {
			fmt.Println(t)
		}
		return
	}
	tap := strings.ToLower(o.Pos[0])
	if strings.Count(tap, "/") != 1 {
		ui.Odie("Invalid tap name: %q", o.Pos[0])
	}
	if tap == "homebrew/core" || tap == "homebrew/cask" {
		fmt.Printf("%s is provided by the formulae.brew.sh API; nothing to tap.\n", tap)
		return
	}
	a := append([]string{"bootstrap", "packages", "brew", "tap"}, mise.TapScopeArgs()...)
	if o.Has("dry-run") {
		a = append(a, "-n")
	}
	a = append(a, tap)
	if len(o.Pos) > 1 {
		a = append(a, o.Pos[1])
	} else if v, ok := o.Val("custom-remote"); ok && v != "" {
		a = append(a, v)
	}
	if code := mise.RunMise(a...); code != 0 {
		ui.Exit(code)
	}
}

func cmdUntap(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if len(o.Pos) == 0 {
		ui.Odie("Invalid usage: This command requires at least 1 tap argument.")
	}
	a := append([]string{"bootstrap", "packages", "brew", "untap"}, mise.TapScopeArgs()...)
	if o.Has("dry-run") {
		a = append(a, "-n")
	}
	n := len(a)
	failed := false
	for _, t := range o.Pos {
		t = strings.ToLower(t)
		if homebrew.IsLocalTap(t) {
			// a tap from `brew tap-new`, `brew extract` or a clone lives in
			// Library/Taps; mise only knows it if it was tapped through mise
			if !untapLocal(t, o.Has("force"), o.Has("dry-run")) {
				failed = true
				continue
			}
			if _, ok := homebrew.ConfiguredTapURLs()[t]; !ok {
				continue
			}
		}
		a = append(a, t)
	}
	if len(a) > n {
		if code := mise.RunMise(a...); code != 0 {
			ui.Exit(code)
		}
	}
	if failed {
		ui.Exit(1)
	}
}

// untapLocal removes a tap's directory, as Tap#uninstall does, unless
// formulae from it are installed (and --force isn't given).
func untapLocal(tap string, force, dry bool) bool {
	var installed []string
	for _, n := range homebrew.InstalledFormulae() {
		if r := homebrew.ReadReceipt(homebrew.KegPath(n, homebrew.CurrentVersion(n))); r != nil && strings.EqualFold(r.Source.Tap, tap) {
			installed = append(installed, n)
		}
	}
	if len(installed) > 0 && !force {
		kind := "formula"
		if len(installed) > 1 {
			kind = "formulae"
		}
		if envSet("HOMEBREW_DEVELOPER") {
			ui.Opoo("Untapping %s even though it contains the following installed %s:\n%s", tap, kind, strings.Join(installed, "\n"))
		} else {
			ui.Onoe("Refusing to untap %s because it contains the following installed %s:\n%s", tap, kind, strings.Join(installed, "\n"))
			return false
		}
	}
	dir := homebrew.LocalTapPath(tap)
	if dry {
		fmt.Printf("Would untap %s (%s)\n", tap, dir)
		return true
	}
	ti := homebrew.LoadTapIndex(tap)
	var contents []string
	if ti != nil {
		if c := len(ti.Casks); c > 0 {
			contents = append(contents, ui.Plural(c, "cask"))
		}
		if c := len(ti.Formulae); c > 0 {
			contents = append(contents, ui.Plural(c, "formula"))
		}
	}
	files, size := homebrew.DiskUsage(dir)
	fmt.Fprintf(os.Stderr, "Untapping %s...\n", tap)
	if err := os.RemoveAll(dir); err != nil {
		ui.Onoe("%v", err)
		return false
	}
	_ = os.Remove(filepath.Dir(dir)) // the user's directory, when now empty
	delete(homebrew.TapIndexCache, tap)
	what := ""
	if len(contents) > 0 {
		what = " " + strings.Join(contents, " and ")
	}
	fmt.Fprintf(os.Stderr, "Untapped%s (%s, %s).\n", what, ui.Plural(files, "file"), humanSize(size))
	return true
}

func cmdTapInfo(args []string) {
	o := parseArgs(args, nil, nil)
	taps := homebrew.ConfiguredTaps()
	names := o.Pos
	if len(names) == 0 || o.Has("installed") {
		names = nil
		for t := range taps {
			names = append(names, t)
		}
		sort.Strings(names)
	}
	type info struct {
		Name       string   `json:"name"`
		User       string   `json:"user"`
		Repo       string   `json:"repo"`
		Repository string   `json:"repository"`
		Path       string   `json:"path"`
		Installed  bool     `json:"installed"`
		Official   bool     `json:"official"`
		Trusted    bool     `json:"trusted"`
		Formulae   []string `json:"formula_names"`
		Casks      []string `json:"cask_tokens"`
		Remote     string   `json:"remote,omitempty"`
		Custom     *bool    `json:"custom_remote,omitempty"`
	}
	var out []info
	for _, t := range names {
		t = strings.ToLower(t)
		parts := strings.SplitN(t, "/", 2)
		if len(parts) != 2 {
			ui.Odie("Invalid tap name: %q", t)
		}
		url, ok := taps[t]
		if url == "" {
			url = defaultTapURL(t)
		}
		formulae, casks := []string{}, []string{}
		if ti := homebrew.LoadTapIndex(t); ti != nil {
			for n := range ti.Formulae {
				formulae = append(formulae, t+"/"+n)
			}
			for n := range ti.Casks {
				casks = append(casks, t+"/"+n)
			}
		} else {
			for _, n := range homebrew.InstalledFormulae() {
				if r := homebrew.ReadReceipt(homebrew.KegPath(n, homebrew.CurrentVersion(n))); r != nil && strings.EqualFold(r.Source.Tap, t) {
					formulae = append(formulae, t+"/"+n)
				}
			}
		}
		sort.Strings(formulae)
		sort.Strings(casks)
		repo := strings.TrimPrefix(parts[1], "homebrew-")
		it := info{Name: t, User: parts[0], Repo: repo, Repository: repo, Path: homebrew.LocalTapPath(t), Installed: ok || homebrew.IsLocalTap(t),
			Official: parts[0] == "homebrew", Trusted: homebrew.TrustedTap(t), Formulae: formulae, Casks: casks}
		if it.Installed {
			custom := homebrew.TapRemote(t) != ""
			it.Remote, it.Custom = url, &custom
		}
		out = append(out, it)
	}
	if v, ok := o.Val("json"); ok {
		// A bare --json means v1, Homebrew's default and only version.
		if v != "" && v != "v1" {
			ui.Odie("Invalid usage: invalid JSON version: %s", v)
		}
		printJSON(out)
		return
	}
	if len(o.Pos) == 0 && !o.Has("installed") {
		fmt.Printf("%s\n", ui.Plural(len(out), "tap"))
		return
	}
	for i, t := range out {
		if i > 0 {
			fmt.Println()
		}
		state := "Not installed"
		if t.Installed {
			state = "Installed"
		}
		fmt.Printf("%s: %s\n", t.Name, state)
		if !t.Installed {
			continue
		}
		if !homebrew.TrustNotRequired() {
			fmt.Println(map[bool]string{true: "Trusted", false: "Untrusted"}[t.Trusted])
		}
		var contents []string
		if len(t.Casks) > 0 {
			contents = append(contents, ui.Plural(len(t.Casks), "cask"))
		}
		if len(t.Formulae) > 0 {
			contents = append(contents, ui.Plural(len(t.Formulae), "formula"))
		}
		if len(contents) == 0 {
			fmt.Println("No commands/casks/formulae")
		} else {
			fmt.Println(strings.Join(contents, ", "))
		}
		if paths.IsDir(t.Path) {
			n, size := homebrew.DiskUsage(t.Path)
			fmt.Printf("%s (%s, %s)\n", t.Path, ui.Plural(n, "file"), humanSize(size))
		}
		fmt.Printf("From: %s\n", t.Remote)
	}
}
