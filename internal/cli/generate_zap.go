package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew generate-zap` (dev-cmd/generate-zap.rb).

var zapUserTrashPaths = []string{"Desktop", "Documents", "Library", "Library/Application Scripts",
	"Library/Application Support", "Library/Application Support/CrashReporter",
	"Library/Application Support/com.apple.sharedfilelist/com.apple.LSSharedFileList.ApplicationRecentDocuments",
	"Library/Caches", "Library/Caches/com.apple.helpd/Generated",
	"Library/Caches/com.apple.helpd/SDMHelpData/Other/English/HelpSDMIndexFile", "Library/Containers",
	"Library/Cookies", "Library/Group Containers", "Library/HTTPStorages", "Library/Internet Plug-Ins",
	"Library/LaunchAgents", "Library/Logs", "Library/Logs/DiagnosticReports", "Library/PreferencePanes",
	"Library/Preferences", "Library/Preferences/ByHost", "Library/Saved Application State", "Library/WebKit", "Music"}

var zapSystemDeletePaths = []string{"/Library/Application Support", "/Library/Caches", "/Library/Frameworks",
	"/Library/LaunchAgents", "/Library/LaunchDaemons", "/Library/Logs", "/Library/PreferencePanes",
	"/Library/Preferences", "/Library/PrivilegedHelperTools", "/Library/Screen Savers",
	"/Library/ScriptingAdditions", "/Library/Services", "/Users/Shared", "/etc/newsyslog.d"}

var zapRmdirExclusions = []string{"Library/Application Support/CrashReporter",
	"Library/Application Support/com.apple.sharedfilelist/com.apple.LSSharedFileList.ApplicationRecentDocuments",
	"/Library/Application Support", "/Library/Caches", "/Library/Preferences"}

var (
	zapUUIDRe       = regexp.MustCompile(`(?i)[0-9A-F]{8}(?:-[0-9A-F]{4}){3}-[0-9A-F]{12}`)
	zapSharedFileRe = regexp.MustCompile(`\.sfl\d$`)
)

func cmdGenerateZap(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if o.Has("name") && o.Has("tap-source") {
		ui.Odie("Options --name and --tap-source are mutually exclusive.")
	}
	if len(o.Pos) != 1 {
		ui.Odie("Invalid usage: This command requires exactly 1 cask or name argument.")
	}
	var patterns []string
	switch {
	case o.Has("name"):
		patterns = zapPatternsFromApps([]string{"/Applications/" + o.Pos[0] + ".app"})
	case o.Has("tap-source"):
		path := o.Pos[0]
		tap := tapFromPath(filepath.Dir(path))
		if tap == "" {
			ui.Odie("%s is not in a tap.", path)
		}
		token := strings.TrimSuffix(filepath.Base(path), ".rb")
		patterns = zapPatternsFromCask(token, tap+"/"+token, tap, path)
	default:
		ref := resolvePackage(o.Pos[0], o.withFlag("cask", ""))
		if ref.c == nil {
			ui.Odie("No available cask with the name \"%s\".", o.Pos[0])
		}
		c := ref.c
		tap := c.Tap
		if tap == "" {
			tap = "homebrew/cask"
		}
		full := c.Token
		if tap != "homebrew/cask" {
			full = tap + "/" + c.Token
		}
		path, err := fetchSourceFile(sourceFor(full, Opts{flags: map[string]string{"cask": ""}}))
		if err != nil {
			ui.Odie("%v", err)
		}
		patterns = zapPatternsFromCask(c.Token, full, tap, path)
	}

	quoted := make([]string, len(patterns))
	for i, p := range patterns {
		quoted[i] = `"` + p + `"`
	}
	ui.Ohai("Scanning for files matching %s...", toSentence(quoted, "and"))
	trash, err := zapScan(zapUserTrashPaths, true, patterns)
	if err == nil {
		var root []string
		root, err = zapScanHomeRoot(patterns)
		trash = append(trash, root...)
	}
	var del []string
	if err == nil {
		del, err = zapScan(zapSystemDeletePaths, false, patterns)
	}
	if err != nil {
		msg := "Unable to generate a complete zap stanza: " + err.Error()
		if !fullDiskAccessEnabled() {
			msg += " Please enable Full Disk Access for your terminal under System Settings → Privacy & Security → Full Disk Access."
		}
		ui.Odie("%s", msg)
	}
	trash = zapGlobSharedFilelists(zapReplaceUUIDs(zapCollapse(trash)))
	del = zapGlobSharedFilelists(zapReplaceUUIDs(zapCollapse(del)))
	rmdir := zapRmdirCandidates(append(append([]string{}, trash...), del...))
	if len(trash) == 0 && len(del) == 0 {
		ui.Opoo("No files found matching %s.\nOnly use `zap :not_required` if the app has been launched at least once.", toSentence(quoted, "and"))
		fmt.Println("zap :not_required")
		return
	}
	var directives []string
	for _, d := range []struct {
		key   string
		paths []string
	}{{"trash", trash}, {"delete", del}, {"rmdir", rmdir}} {
		if len(d.paths) > 0 {
			directives = append(directives, zapDirective(d.key, d.paths))
		}
	}
	fmt.Println("zap " + strings.Join(directives, ",\n"))
}

// fullDiskAccessEnabled is Cask::Utils.full_disk_access_enabled?: the TCC
// database is only readable with Full Disk Access.
func fullDiskAccessEnabled() bool {
	f, err := os.Open("/Library/Application Support/com.apple.TCC/TCC.db")
	if err != nil {
		return false
	}
	f.Close()
	return true
}

func zapPatternsFromCask(token, full, tap, path string) []string {
	d, err := describeCaskFile(token, full, tap, path, targetPlatform())
	if err != nil {
		ui.Odie("%v", err)
	}
	for _, a := range d.Artifacts {
		if a.Key == "app" {
			t := a.Target
			if strings.HasPrefix(t, "$APPDIR") {
				t = "/Applications" + strings.TrimPrefix(t, "$APPDIR")
			}
			return zapPatternsFromApps([]string{t})
		}
	}
	words := strings.Fields(strings.ReplaceAll(token, "-", " "))
	for i, w := range words {
		words[i] = strings.ToUpper(w[:1]) + strings.ToLower(w[1:])
	}
	tokenPattern := strings.Join(words, " ")
	var receipts []string
	for _, a := range d.Artifacts {
		if a.Key != "uninstall" && a.Key != "zap" {
			continue
		}
		list, _ := a.Args.([]any)
		for _, x := range list {
			m, _ := x.(map[string]any)
			switch p := m["pkgutil"].(type) {
			case string:
				receipts = append(receipts, p)
			case []any:
				for _, y := range p {
					if s, ok := y.(string); ok {
						receipts = append(receipts, s)
					}
				}
			}
		}
	}
	var apps []string
	if _, err := exec.LookPath("pkgutil"); err == nil {
		appRe := regexp.MustCompile(`(?i)\A(.*?\.app)(?:/|\z)`)
		seen := map[string]bool{}
		for _, r := range uniqStrings(receipts) {
			out, _ := exec.Command("pkgutil", "--pkgs="+r).Output()
			for _, pkg := range strings.Fields(string(out)) {
				info, _ := exec.Command("pkgutil", "--pkg-info", pkg).Output()
				vol := "/"
				for _, l := range strings.Split(string(info), "\n") {
					if v, ok := strings.CutPrefix(l, "volume: "); ok {
						vol = v
					}
					if v, ok := strings.CutPrefix(l, "location: "); ok && v != "" {
						vol = filepath.Join(vol, v)
					}
				}
				files, _ := exec.Command("pkgutil", "--files", pkg).Output()
				for _, f := range strings.Split(string(files), "\n") {
					if m := appRe.FindStringSubmatch(filepath.Join(vol, f)); m != nil && !seen[m[1]] {
						seen[m[1]] = true
						if paths.IsDir(m[1]) {
							apps = append(apps, m[1])
						}
					}
				}
			}
		}
	}
	if len(apps) > 0 {
		ui.Ohai("No app artifact found in cask \"%s\"; using installed package receipts.", token)
		patterns := zapPatternsFromApps(apps)
		found := false
		for _, p := range patterns {
			if strings.EqualFold(p, tokenPattern) {
				found = true
			}
		}
		if !found {
			patterns = append(patterns, tokenPattern)
		}
		return patterns
	}
	ui.Ohai("No app artifact or installed package app found in cask \"%s\"; using token as app name.", token)
	return []string{tokenPattern}
}

func uniqStrings(in []string) []string {
	var out []string
	for _, s := range in {
		if !contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func zapPatternsFromApps(apps []string) []string {
	var out []string
	for _, app := range apps {
		out = append(out, strings.TrimSuffix(filepath.Base(app), ".app"))
		plist := filepath.Join(app, "Contents", "Info.plist")
		if f, err := os.Open(plist); err == nil {
			f.Close()
			if id := plistValue(plist, "CFBundleIdentifier"); id != "" {
				out = append(out, id)
			}
		}
	}
	return uniqStrings(out)
}

func zapNormalize(p string) string {
	home := paths.HomeDir()
	if strings.HasPrefix(p, home) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}

// zapChildren is each_readable_child: Dir.each_child, skipping directories
// it may not read (EACCES/EPERM, e.g. macOS-protected paths); any other
// error aborts the scan.
func zapChildren(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names, nil
}

func zapMatches(entry string, patterns []string) bool {
	l := strings.ToLower(entry)
	for _, p := range patterns {
		if strings.Contains(l, strings.ToLower(p)) {
			return true
		}
	}
	return false
}

func zapScan(dirs []string, homeRelative bool, patterns []string) ([]string, error) {
	home := paths.HomeDir()
	var out []string
	for _, dir := range dirs {
		full := dir
		if homeRelative {
			full = filepath.Join(home, dir)
		}
		if !paths.IsDir(full) {
			continue
		}
		children, err := zapChildren(full)
		if err != nil {
			return nil, err
		}
		for _, c := range children {
			if zapMatches(c, patterns) {
				out = append(out, zapNormalize(filepath.Join(full, c)))
			}
		}
	}
	out = uniqStrings(out)
	sort.Strings(out)
	return out, nil
}

func zapScanHomeRoot(patterns []string) ([]string, error) {
	children, err := zapChildren(paths.HomeDir())
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range children {
		if strings.HasPrefix(c, ".") && zapMatches(c, patterns) {
			out = append(out, zapNormalize(filepath.Join(paths.HomeDir(), c)))
		}
	}
	sort.Strings(out)
	return out, nil
}

// zapCollapse is collapse_to_wildcards.
func zapCollapse(ps []string) []string {
	var order []string
	groups := map[string][]string{}
	for _, p := range ps {
		d := filepath.Dir(p)
		if _, ok := groups[d]; !ok {
			order = append(order, d)
		}
		groups[d] = append(groups[d], p)
	}
	var out []string
	for _, d := range order {
		entries := groups[d]
		if len(entries) == 1 {
			out = append(out, entries[0])
			continue
		}
		var bases []string
		for _, e := range entries {
			bases = append(bases, filepath.Base(e))
		}
		for _, n := range zapWildcardGroups(bases) {
			out = append(out, filepath.Join(d, n))
		}
	}
	out = uniqStrings(out)
	sort.Strings(out)
	return out
}

func zapWildcardGroups(names []string) []string {
	if len(names) <= 1 {
		return names
	}
	used := make([]bool, len(names))
	var out []string
	for i, n := range names {
		if used[i] {
			continue
		}
		group := []int{i}
		for j, other := range names {
			if i != j && !used[j] && strings.HasPrefix(other, n) {
				group = append(group, j)
			}
		}
		if len(group) > 1 {
			out = append(out, n+"*")
			for _, g := range group {
				used[g] = true
			}
		} else {
			out = append(out, n)
		}
	}
	return out
}

func zapReplaceUUIDs(ps []string) []string {
	var out []string
	for _, p := range ps {
		out = append(out, zapUUIDRe.ReplaceAllString(p, "*"))
	}
	out = uniqStrings(out)
	sort.Strings(out)
	return out
}

func zapGlobSharedFilelists(ps []string) []string {
	var out []string
	for _, p := range ps {
		out = append(out, zapSharedFileRe.ReplaceAllString(p, ".sfl*"))
	}
	out = uniqStrings(out)
	sort.Strings(out)
	return out
}

func zapRmdirCandidates(ps []string) []string {
	home := paths.HomeDir()
	re := regexp.MustCompile(`/(Application Support|Containers|Group Containers)/`)
	var out []string
	for _, p := range ps {
		expanded := p
		if strings.HasPrefix(p, "~") {
			expanded = filepath.Join(home, p[min(2, len(p)):])
		}
		parent := filepath.Dir(expanded)
		if !re.MatchString(parent) {
			continue
		}
		n := zapNormalize(parent)
		excluded := false
		for _, e := range zapRmdirExclusions {
			if n == "~/"+e || n == e {
				excluded = true
			}
		}
		if excluded || contains(ps, n) {
			continue
		}
		out = append(out, n)
	}
	out = uniqStrings(out)
	sort.Strings(out)
	return out
}

func zapDirective(key string, ps []string) string {
	if len(ps) == 1 {
		return fmt.Sprintf("%s: \"%s\"", key, ps[0])
	}
	items := make([]string, len(ps))
	for i, p := range ps {
		items[i] = "       \"" + p + "\""
	}
	return key + ": [\n" + strings.Join(items, ",\n") + ",\n     ]"
}
