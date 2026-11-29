package cli

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew bump-unversioned-casks` (dev-cmd/bump-unversioned-casks.rb with
// unversioned_cask_checker.rb and bundle_version.rb).

// bundleVersion is Homebrew::BundleVersion.
type bundleVersion struct{ short, version string }

func newBundleVersion(short, ver string) *bundleVersion {
	if ver != "" {
		short = regexp.MustCompile(`\s*\(`+regexp.QuoteMeta(ver)+`\)\z`).ReplaceAllString(short, "")
	}
	short, ver = strings.TrimSpace(short), strings.TrimSpace(ver)
	if short == "" && ver == "" {
		return nil
	}
	return &bundleVersion{short, ver}
}

func bundleVersionFromPlist(p string) *bundleVersion {
	return newBundleVersion(plistValue(p, "CFBundleShortVersionString"), plistValue(p, "CFBundleVersion"))
}

// nice is BundleVersion#nice_version.
func (b *bundleVersion) nice() string {
	s, v := b.short, b.version
	dotted := regexp.MustCompile(`\A\d+(\.\d+)+\z`)
	switch {
	case s != "" && s == v:
		return s
	case s != "" && v != "":
		if dotted.MatchString(v) && strings.HasPrefix(v, s+".") {
			return v
		}
		if dotted.MatchString(s) && strings.HasPrefix(s, v+".") {
			return s
		}
		if regexp.MustCompile(`\A\d+(\.\d+)*\z`).MatchString(s) && regexp.MustCompile(`\A\d+\z`).MatchString(v) {
			if strings.HasPrefix(s, v+".") || strings.HasSuffix(s, "."+v) {
				return s
			}
			return s + "," + v
		}
	}
	var parts []string
	for _, x := range []string{s, v} {
		if x != "" {
			parts = append(parts, x)
		}
	}
	return strings.Join(parts, ",")
}

// topLevelInfoPlists is top_level_info_plists.
func topLevelInfoPlists(ps []string) []string {
	var tops []string
	for _, p := range ps {
		tops = append(tops, filepath.Dir(filepath.Dir(p)))
	}
	var out []string
	for _, p := range ps {
		nested := false
		anc := filepath.Dir(filepath.Dir(filepath.Dir(p)))
		for anc != "/" && anc != "." {
			if contains(tops, anc) {
				nested = true
				break
			}
			anc = filepath.Dir(anc)
		}
		if !nested {
			out = append(out, p)
		}
	}
	return out
}

func globAll(root, name string) []string {
	var out []string
	_ = filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err == nil && filepath.Base(p) == name {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func infoPlistsUnder(root, bundle string) []string {
	var ps []string
	for _, b := range globAll(root, bundle) {
		if p := filepath.Join(b, "Contents", "Info.plist"); fileExists(p) {
			ps = append(ps, p)
		}
	}
	sort.Strings(ps)
	return topLevelInfoPlists(ps)
}

type unversionedChecker struct {
	a       *caskAuditor
	apps    []string
	pkgs    []string
	qlplugs []string
}

// guessVersion is UnversionedCaskChecker#guess_cask_version.
func (u *unversionedChecker) guessVersion() string {
	if len(u.apps) == 0 && len(u.pkgs) == 0 && len(u.qlplugs) == 0 {
		ui.Opoo("Cask %s does not contain any apps, qlplugins or PKG installers.", u.a.token)
		return ""
	}
	dir := u.a.extractArtifacts()
	if dir == "" {
		return ""
	}
	defer os.RemoveAll(dir)
	u.a.extracted = ""
	for _, app := range u.apps {
		for _, p := range infoPlistsUnder(dir, filepath.Base(app)) {
			if v := bundleVersionFromPlist(p); v != nil {
				return v.nice()
			}
		}
	}
	for _, pkg := range u.pkgs {
		for _, pp := range globAll(dir, filepath.Base(pkg)) {
			var packages []string
			if out, err := exec.Command("installer", "-plist", "-pkginfo", "-pkg", pp).Output(); err == nil {
				for _, m := range regexp.MustCompile(`<key>Package</key>\s*<string>([^<]*)</string>`).FindAllStringSubmatch(string(out), -1) {
					packages = append(packages, m[1])
				}
			}
			ext, err := os.MkdirTemp(buildTemp(), "cask-checker")
			if err != nil {
				continue
			}
			_ = os.Remove(ext)
			if out, err := exec.Command("pkgutil", "--expand-full", pp, ext).CombinedOutput(); err != nil {
				ui.Onoe("Failed to extract %s: %s", filepath.Base(pp), strings.TrimSpace(string(out)))
				_ = os.RemoveAll(ext)
				continue
			}
			var vs []string
			for _, p := range topLevelInfoPlists(globAll(ext, "Info.plist")) {
				if strings.HasSuffix(filepath.Dir(p), "Contents") {
					if v := bundleVersionFromPlist(p); v != nil && !contains(vs, v.nice()) {
						vs = append(vs, v.nice())
					}
				}
			}
			if len(vs) == 1 {
				_ = os.RemoveAll(ext)
				return vs[0]
			}
			if b, err := os.ReadFile(filepath.Join(ext, "PackageInfo")); err == nil {
				if v := bundleVersionFromPackageInfo(string(b)); v != nil {
					_ = os.RemoveAll(ext)
					return v.nice()
				}
			} else if len(packages) == 1 {
				ui.Onoe("%s does not contain a `PackageInfo` file.", filepath.Base(pp))
			}
			if b, err := os.ReadFile(filepath.Join(ext, "Distribution")); err == nil {
				if m := regexp.MustCompile(`<product[^>]*\bversion="([^"]+)"`).FindSubmatch(b); m != nil {
					_ = os.RemoveAll(ext)
					return string(m[1])
				}
			}
			if len(packages) != 1 {
				ui.Opoo("%s contains multiple packages: %s", filepath.Base(pp), rubyArray(packages))
			}
			_ = os.RemoveAll(ext)
		}
	}
	return ""
}

// bundleVersionFromPackageInfo is BundleVersion.from_package_info.
func bundleVersionFromPackageInfo(xml string) *bundleVersion {
	m := regexp.MustCompile(`(?s)<bundle-version>.*?<bundle\b[^>]*\bid="([^"]+)"`).FindStringSubmatch(xml)
	if m == nil {
		return nil
	}
	for _, b := range regexp.MustCompile(`<bundle\b[^>]*>`).FindAllString(xml, -1) {
		if !strings.Contains(b, `id="`+m[1]+`"`) {
			continue
		}
		attr := func(k string) string {
			if a := regexp.MustCompile(k + `="([^"]*)"`).FindStringSubmatch(b); a != nil {
				return a[1]
			}
			return ""
		}
		return newBundleVersion(attr("CFBundleShortVersionString"), attr("CFBundleVersion"))
	}
	return nil
}

// resolvedTimeFileSize is CurlDownloadStrategy#resolved_time_file_size.
func resolvedTimeFileSize(u string) (string, int64) {
	out, err := exec.Command("curl", "--silent", "--head", "--location", "--max-time", "60", "--user-agent", homebrewCurlUA(), u).Output()
	if err != nil {
		return "", 0
	}
	blocks := strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n\n")
	last := ""
	for _, b := range blocks {
		if strings.TrimSpace(b) != "" {
			last = b
		}
	}
	var t string
	var size int64
	for _, l := range strings.Split(last, "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.ToLower(k) {
		case "last-modified":
			if pt, err := time.Parse(time.RFC1123, v); err == nil {
				t = pt.UTC().Format(time.RFC3339)
			}
		case "content-length":
			size, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	return t, size
}

func cmdBumpUnversionedCasks(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if len(o.Pos) == 0 {
		ui.Odie("Invalid usage: This command requires at least 1 cask or tap argument.")
	}
	stateFile, _ := o.Val("state-file")
	if strings.TrimSpace(stateFile) == "" {
		stateFile = filepath.Join(paths.MiseBrewCacheDir(), "bump_unversioned_casks.json")
	}
	stateFile, _ = filepath.Abs(stateFile)
	_ = os.MkdirAll(filepath.Dir(stateFile), 0o755)
	state := map[string]map[string]any{}
	if b, err := os.ReadFile(stateFile); err == nil {
		_ = json.Unmarshal(b, &state)
	}
	homebrew.EnsureAPI()
	var casks []*homebrew.Cask
	for _, n := range o.Pos {
		if strings.Count(n, "/") == 1 {
			tap := tapArg(n)
			if ti := homebrew.LoadTapIndex(tap); ti != nil {
				var names []string
				for t := range ti.Casks {
					names = append(names, t)
				}
				sort.Strings(names)
				for _, t := range names {
					if c := homebrew.LookupTapCask(tap + "/" + t); c != nil {
						casks = append(casks, c)
					}
				}
			}
			continue
		}
		ref := resolvePackage(n, o.withFlag("cask", ""))
		if ref.c != nil {
			casks = append(casks, ref.c)
		}
	}
	type entry struct {
		c                    *homebrew.Cask
		full, tap, path, src string
		d                    *caskDescription
	}
	var unversioned []entry
	for _, c := range casks {
		tap := c.Tap
		if tap == "" {
			tap = "homebrew/cask"
		}
		full := tap + "/" + c.Token
		path, err := fetchSourceFile(sourceFor(full, Opts{flags: map[string]string{"cask": ""}}))
		if err != nil {
			continue
		}
		d, err := describeCaskFile(c.Token, full, tap, path, targetPlatform())
		if err != nil || d.URL == "" || d.LivecheckDefined {
			continue
		}
		src, _ := os.ReadFile(path)
		a := &caskAuditor{token: c.Token, full: full, tap: tap, path: path, d: d, src: string(src)}
		if !a.urlUnversioned() {
			continue
		}
		unversioned = append(unversioned, entry{c, full, tap, path, string(src), d})
	}
	ui.Ohai("Unversioned Casks: %d (%d cached)", len(unversioned), len(state))
	var checked, unchecked []entry
	for _, e := range unversioned {
		if _, ok := state[e.full]; ok {
			checked = append(checked, e)
		} else {
			unchecked = append(unchecked, e)
		}
	}
	rand.Shuffle(len(unchecked), func(i, j int) { unchecked[i], unchecked[j] = unchecked[j], unchecked[i] })
	sort.SliceStable(checked, func(i, j int) bool {
		return fmt.Sprint(state[checked[i].full]["check_time"]) < fmt.Sprint(state[checked[j].full]["check_time"])
	})
	queue := append(unchecked, checked...)
	var end time.Time
	if l, ok := o.Val("limit"); ok && strings.TrimSpace(l) != "" {
		n, _ := strconv.Atoi(l)
		end = time.Now().Add(time.Duration(n) * time.Minute)
	}
	dry := o.Has("dry-run")
	for _, e := range queue {
		if !end.IsZero() && end.Before(time.Now()) {
			break
		}
		ui.Ohai("Checking %s", e.full)
		u := &unversionedChecker{a: &caskAuditor{token: e.c.Token, full: e.full, tap: e.tap, path: e.path, d: e.d, src: e.src, online: true}}
		for _, art := range e.d.Artifacts {
			switch art.Key {
			case "app":
				u.apps = append(u.apps, art.Source)
			case "pkg":
				u.pkgs = append(u.pkgs, art.Source)
			case "qlplugin":
				u.qlplugs = append(u.qlplugs, art.Source)
			}
		}
		if len(u.apps) != 1 && len(u.pkgs) != 1 && len(u.qlplugs) != 1 {
			ui.Opoo("Skipping, not a single-app or PKG cask.")
			continue
		}
		prev := state[e.full]
		if t, err := time.Parse(time.RFC3339, fmt.Sprint(prev["check_time"])); err == nil && time.Since(t).Hours() < 24 {
			ui.Opoo("Skipping, already checked within the last 24 hours.")
			continue
		}
		checkTime := time.Now()
		mtime, size := resolvedTimeFileSize(e.d.URL)
		var sha, ver string
		lastSize, _ := prev["file_size"].(float64)
		if fmt.Sprint(prev["time"]) != mtime || int64(lastSize) != size || prev == nil {
			// fetch without checksum verification
			e.d.SHA256 = "no_check"
			if f := u.a.fetchDownload(); f != "" {
				sha = fileSHA(f)
			} else {
				for _, p := range u.a.errors {
					ui.Onoe("%s", p.message)
				}
			}
			if sha != "" && fmt.Sprint(prev["sha256"]) != sha {
				ver = u.guessVersion()
			}
		}
		if ver != "" {
			if e.d.Version == ver {
				ui.Oh1("Cask %s is up-to-date at %s", e.c.Token, ver)
			} else {
				a := []string{"bump-cask-pr", "--version", ver, "--sha256", ":no_check", "--message",
					"Automatic update via `brew bump-unversioned-casks`.", e.full}
				if dry {
					a = append(a, "--dry-run")
					ui.Oh1("Would bump %s from %s to %s", e.c.Token, e.d.Version, ver)
				} else {
					ui.Oh1("Bumping %s from %s to %s", e.c.Token, e.d.Version, ver)
				}
				if code := runSelf(a...); code != 0 {
					ui.Onoe("Failure while executing; `%s %s` exited with %d.", brewFile(), strings.Join(a, " "), code)
				}
			}
		}
		ns := map[string]any{"sha256": nil, "check_time": checkTime.Format(time.RFC3339), "time": nil, "file_size": nil}
		if sha != "" {
			ns["sha256"] = sha
		}
		if mtime != "" {
			ns["time"] = mtime
		}
		if size > 0 {
			ns["file_size"] = size
		}
		state[e.full] = ns
		if !dry {
			b, _ := json.MarshalIndent(state, "", "  ")
			_ = os.WriteFile(stateFile, b, 0o644)
		}
	}
}
