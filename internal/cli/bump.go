package cli

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// `brew bump` (dev-cmd/bump.rb with utils/repology.rb). Its --prepare-prs,
// --commit-pr-from and --sign-pr are BrewTestBot's autobump workflow.

var (
	livecheckMessageRe = regexp.MustCompile(`(?i)^(?:error:|skipped|unable to get(?: throttled)? versions)`)
	pypiUnstableRe     = regexp.MustCompile(`(?i)^(?:\d+!)?\d+(?:\.\d+)*(?:a|b|rc)\d+|\.dev\d+$`)
)

const newerThanUpstreamMsg = " (newer than upstream)"

var versionTypes = []string{"general", "arm", "intel", "linux_arm", "linux_intel"}

type bumpPkg struct {
	f     *homebrew.Formula
	c     *homebrew.Cask
	cdesc *caskDescription
	src   string
}

func (p bumpPkg) name(full bool) string {
	if p.f != nil {
		if full {
			return homebrew.QualifiedFormulaName(p.f)
		}
		return p.f.Name
	}
	if full && p.c.Tap != "" && p.c.Tap != "homebrew/cask" {
		return p.c.Tap + "/" + p.c.Token
	}
	return p.c.Token
}

func (p bumpPkg) tap() string {
	if p.f != nil {
		if p.f.Tap == "" {
			return "homebrew/core"
		}
		return p.f.Tap
	}
	if p.c.Tap == "" {
		return "homebrew/cask"
	}
	return p.c.Tap
}

func (p bumpPkg) lc() lcPackage {
	if p.f != nil {
		return lcFormula(p.f)
	}
	return lcCask(p.c)
}

func isBumpMessage(v string) bool { return livecheckMessageRe.MatchString(v) }

// lcCompare is Livecheck::LivecheckVersion comparison for the package.
func (p bumpPkg) lcCompare(a, b string) int {
	if p.c != nil {
		return caskVersionCompare(a, b)
	}
	return version.Compare(a, b)
}

type bumpVersionInfo struct {
	kind, versionName               string
	deprecated, multiple, newerThan map[string]bool
	current, newV                   map[string]string
	resources                       []bumpResourceInfo
	repology                        string
	repologyIsVersion               bool
	cooldownSkipped                 map[string]string
	duplicatePRs, openPRs           string
	livecheckDefined, throttled     bool
}

type bumpResourceInfo struct {
	name, current, latest string
	hasLatest             bool
	outdated, newerThan   bool
}

func (i *bumpVersionInfo) notes(t string) string {
	n := ""
	if i.newerThan[t] {
		n += newerThanUpstreamMsg
	}
	if i.deprecated[t] {
		n += " (deprecated)"
	}
	return n
}

type bumpRunner struct {
	o                       Opts
	repology, noPRs, openPR bool
	writePRTo               string
}

// repologySingle is Repology.single_package_query.
func repologySingle(name string) []map[string]any {
	out, err := exec.Command("curl", "--fail", "--location", "--silent", "--user-agent", homebrewCurlUA(),
		"https://repology.org/api/v1/project/"+url.PathEscape(name)).Output()
	if err != nil {
		ui.Odebug("curl exit %d", exitCode(err))
		return nil
	}
	var l []map[string]any
	if json.Unmarshal(out, &l) != nil {
		return nil
	}
	return l
}

// repologyLatest is Repology.latest_version: a version, or a message.
func repologyLatest(repos []map[string]any, repository string) (string, bool) {
	var mine []map[string]any
	for _, r := range repos {
		if r["repo"] == repository {
			mine = append(mine, r)
		}
	}
	for _, r := range repos {
		if r["status"] == "unique" {
			return "present only in Homebrew", false
		}
	}
	for _, r := range repos {
		if r["status"] == "newest" {
			return fmt.Sprint(r["version"]), true
		}
	}
	_ = mine
	return "no latest version", false
}

// livecheckResult is livecheck_result: the new version (or a message) and
// the newest version skipped by the release cooldown.
func (b *bumpRunner) livecheckResult(p bumpPkg, current string, plat *brewfile.FormulaPlatform) (string, string, map[string]any) {
	livecheckPlatform = plat
	defer func() { livecheckPlatform = nil }()
	out, _, err := runLivecheckPackage(p.lc(), brewfile.LivecheckOptions{JSON: true, Verbose: true})
	if err != nil {
		return "error: " + err.Error(), "", nil
	}
	var m map[string]any
	if json.Unmarshal([]byte(out), &m) != nil || m == nil {
		return "unable to get versions", "", nil
	}
	msgs := func() string {
		var l []string
		for _, x := range anyList(m["messages"]) {
			l = append(l, fmt.Sprint(x))
		}
		return strings.Join(l, "; ")
	}
	switch m["status"] {
	case "error":
		if s := msgs(); s != "" {
			return "error: " + s, "", m
		}
		return "skipped - error", "", m
	case nil:
	default:
		d := msgs()
		if d == "" {
			d = fmt.Sprint(m["status"])
		}
		return "skipped - " + d, "", m
	}
	v, _ := m["version"].(map[string]any)
	if v == nil {
		return "unable to get versions", "", m
	}
	if lt, ok := v["latest_throttled"]; ok {
		if lt == nil {
			return "unable to get throttled versions", "", m
		}
		if p.throttleRate() {
			return fmt.Sprint(lt), "", m
		}
	}
	latest := fmt.Sprint(v["latest"])
	if lt, ok := v["latest_throttled"]; ok && lt != nil {
		latest = fmt.Sprint(lt)
	}
	cd := b.versionWithCooldown(m, latest, current)
	skipped := ""
	if cd != "" {
		strategy, _ := vdig(m, "meta", "strategy").(string)
		if c, ok := compareForStrategy(strategy, cd, latest); ok && c < 0 {
			skipped = latest
		}
		return cd, skipped, m
	}
	return latest, "", m
}

func (p bumpPkg) throttleRate() bool {
	if p.f != nil {
		d := describeFormulaFile(p.f, p.src)
		return d.ThrottleRate != nil
	}
	return p.cdesc != nil && p.cdesc.LivecheckThrottle != nil
}

func compareForStrategy(strategy, a, b string) (int, bool) {
	if strategy == "Npm" {
		return semverCompare(a, b)
	}
	return version.Compare(a, b), true
}

// versionWithCooldown is version_with_cooldown.
func (b *bumpRunner) versionWithCooldown(m map[string]any, latest, current string) string {
	if current == "" || latest == "" {
		return ""
	}
	strategy, _ := vdig(m, "meta", "strategy").(string)
	if c, ok := compareForStrategy(strategy, latest, current); !ok || c <= 0 {
		return ""
	}
	u, _ := vdig(m, "meta", "url", "strategy").(string)
	orig, _ := vdig(m, "meta", "url", "original").(string)
	fetch := func(u string) string {
		if u == "" {
			return ""
		}
		out, err := exec.Command("curl", "--fail-with-body", "--compressed", "--location", "--max-redirs", "5", "--silent",
			"--connect-timeout", "15", "--max-time", "55", "--user-agent", homebrewCurlUA(), u).Output()
		if err != nil {
			return ""
		}
		return string(out)
	}
	type rel struct{ v, t string }
	var releases []rel
	switch strategy {
	case "Crate":
		content := fetch(u)
		pre := semverParse(current) != nil && len(semverParse(current).pre) > 0
		for _, l := range strings.Split(content, "\n") {
			var r map[string]any
			if json.Unmarshal([]byte(l), &r) != nil {
				continue
			}
			vs := fmt.Sprint(r["vers"])
			if r["yanked"] == true || (!pre && semverParse(vs) != nil && len(semverParse(vs).pre) > 0) {
				continue
			}
			releases = append(releases, rel{vs, fmt.Sprint(r["pubtime"])})
		}
	case "Npm":
		var j map[string]any
		if json.Unmarshal([]byte(fetch(strings.TrimSuffix(u, "/latest"))), &j) != nil {
			return ""
		}
		pre := semverParse(current) != nil && len(semverParse(current).pre) > 0
		t, _ := j["time"].(map[string]any)
		for vs, ts := range t {
			if vs == "created" || vs == "modified" {
				continue
			}
			if !pre && semverParse(vs) != nil && len(semverParse(vs).pre) > 0 {
				continue
			}
			releases = append(releases, rel{vs, fmt.Sprint(ts)})
		}
	case "Pypi":
		sm := regexp.MustCompile(`(?i)/packages/(?:[^/]+/)+[^/]+-[^/]+?(\.tar\.[a-z0-9]+|\.[a-z0-9]+|-py3[^/]+\.whl)$`).FindStringSubmatch(orig)
		if sm == nil {
			return ""
		}
		suffix := sm[1]
		var j map[string]any
		if json.Unmarshal([]byte(fetch(u)), &j) != nil {
			return ""
		}
		pre := pypiUnstableRe.MatchString(current)
		rs, _ := j["releases"].(map[string]any)
		for vs, assets := range rs {
			if !pre && pypiUnstableRe.MatchString(vs) {
				continue
			}
			for _, a := range anyList(assets) {
				am, _ := a.(map[string]any)
				if am["yanked"] != true && strings.HasSuffix(fmt.Sprint(am["url"]), suffix) {
					releases = append(releases, rel{vs, fmt.Sprint(am["upload_time_iso_8601"])})
				}
			}
		}
	case "RubyGems":
		mm := regexp.MustCompile(`(?i)/gems/(?:[^/]+?)-\d[^/]*?(?:-([a-z0-9_]+-[a-z0-9_]+))?\.gem$`).FindStringSubmatch(orig)
		if mm == nil {
			return ""
		}
		platform := mm[1]
		if platform == "" {
			platform = "ruby"
		}
		var l []map[string]any
		if json.Unmarshal([]byte(fetch(regexp.MustCompile(`/latest\.json\z`).ReplaceAllString(u, ".json"))), &l) != nil {
			return ""
		}
		pre := regexp.MustCompile(`[a-zA-Z]`).MatchString(current)
		for _, r := range l {
			if fmt.Sprint(r["platform"]) != platform || (r["prerelease"] == true && !pre) {
				continue
			}
			releases = append(releases, rel{fmt.Sprint(r["number"]), fmt.Sprint(r["created_at"])})
		}
	default:
		return ""
	}
	if len(releases) == 0 {
		return ""
	}
	cutoff := time.Now().Add(-24 * time.Hour) // RELEASE_COOLDOWN_DAYS
	best := ""
	for _, r := range releases {
		if r.t == "" || r.t == "<nil>" {
			continue
		}
		if c, ok := compareForStrategy(strategy, r.v, latest); !ok || c > 0 {
			continue
		}
		if c, ok := compareForStrategy(strategy, r.v, current); !ok || c < 0 {
			continue
		}
		t, err := time.Parse(time.RFC3339, r.t)
		if err != nil {
			if t, err = time.Parse("2006-01-02T15:04:05", strings.TrimSuffix(r.t, "Z")); err != nil {
				continue
			}
		}
		if !t.Before(cutoff) {
			continue
		}
		if best == "" {
			best = r.v
		} else if c, ok := compareForStrategy(strategy, r.v, best); ok && c > 0 {
			best = r.v
		}
	}
	if best == "" {
		return current
	}
	return best
}

// compareVersions is compare_versions.
func compareBumpVersions(p bumpPkg, cur, nw map[string]string) (map[string]bool, map[string]bool) {
	mult := map[string]bool{"current": len(cur) > 1, "new": len(nw) > 1}
	pairs := map[string][2]string{}
	for _, t := range versionTypes {
		if _, ok := cur[t]; ok {
			if _, ok := nw[t]; ok {
				pairs[t] = [2]string{cur[t], nw[t]}
			}
		}
	}
	if mult["current"] {
		if g, ok := nw["general"]; ok {
			for _, t := range versionTypes {
				if _, ok := cur[t]; ok {
					if _, ok := nw[t]; !ok {
						if _, done := pairs[t]; !done {
							pairs[t] = [2]string{cur[t], g}
						}
					}
				}
			}
		}
	}
	if _, ok := pairs["general"]; !ok {
		if cg, ok := cur["general"]; ok && mult["new"] {
			highest := ""
			for _, t := range versionTypes {
				if _, inCur := cur[t]; inCur {
					continue
				}
				v, ok := nw[t]
				if !ok || isBumpMessage(v) {
					continue
				}
				if highest == "" || p.lcCompare(v, highest) > 0 {
					highest = v
				}
			}
			pairs["general"] = [2]string{cg, highest}
		}
	}
	newer := map[string]bool{}
	for t, pr := range pairs {
		newer[t] = pr[1] != "" && !isBumpMessage(pr[1]) && p.lcCompare(pr[0], pr[1]) > 0
	}
	return mult, newer
}

func (b *bumpRunner) retrievePRs(p bumpPkg, state, ver string) string {
	repo := tapRemoteRepository(homebrew.LocalTapPath(p.tap()))
	if repo == "" {
		repo = map[string]string{"homebrew/core": "Homebrew/homebrew-core", "homebrew/cask": "Homebrew/homebrew-cask"}[p.tap()]
		if repo == "" {
			owner, r := homebrew.TapRepo(p.tap())
			repo = owner + "/" + r
		}
	}
	name := p.name(false)
	prs := ghFetchPullRequests(name, repo, state, ver)
	if ver == "" {
		var keep []map[string]any
		for _, pr := range prs {
			t := fmt.Sprint(pr["title"])
			if strings.HasPrefix(t, name+" ") && !strings.Contains(t, ": ") {
				keep = append(keep, pr)
			}
		}
		prs = keep
	}
	if len(prs) == 0 {
		return ""
	}
	var l []string
	for _, pr := range prs {
		l = append(l, fmt.Sprintf("%v (%v)", pr["title"], pr["html_url"]))
	}
	return strings.Join(l, ", ")
}

func bumpPlatform(osName, arch string) *brewfile.FormulaPlatform {
	plat := targetPlatform()
	if arch != "" {
		plat.Arch = map[string]string{"arm": "arm64", "intel": "x86_64"}[arch]
	}
	if osName == "linux" {
		plat.OS, plat.MacOSVersion = "linux", ""
	} else if osName != "" {
		plat.OS, plat.MacOSVersion = "macos", osName
	}
	return plat
}

// retrieveVersions is retrieve_versions_by_arch.
func (b *bumpRunner) retrieveVersions(p bumpPkg, repos []map[string]any) *bumpVersionInfo {
	info := &bumpVersionInfo{deprecated: map[string]bool{}, current: map[string]string{}, newV: map[string]string{},
		cooldownSkipped: map[string]string{}}
	withBlocks := p.c != nil && p.cdesc != nil && p.cdesc.onSystem()
	info.kind, info.versionName = "formula", "formula version:"
	repository := "homebrew"
	if p.c != nil {
		info.kind, info.versionName, repository = "cask", "cask version:   ", "homebrew_casks"
	}
	info.repology = "not found"
	if len(repos) > 0 {
		info.repology, info.repologyIsVersion = repologyLatest(repos, repository)
	}
	arches := []string{"arm"}
	if withBlocks {
		arches = []string{"intel", "arm"}
		if deps := p.cdesc.archTypes(); len(deps) > 0 {
			var keep []string
			for _, a := range arches {
				if contains(deps, a) {
					keep = append(keep, a)
				}
			}
			if len(keep) > 0 {
				arches = keep
			}
		}
	}
	type sysOpt struct{ os, arch, key string }
	var opts []sysOpt
	for _, a := range arches {
		key := "general"
		if withBlocks {
			key = a
		}
		opts = append(opts, sysOpt{"", a, key})
	}
	platformSpecific := false
	if p.c != nil && newRbEditor(p.src).onOSBlocksExist() {
		cb := &caskBump{token: p.c.Token, full: p.name(true), tap: p.tap(), path: p.src}
		macos := macOSNewestSupported
		if hostOS, _, mv := homebrew.TargetPlatform(); hostOS == "macos" && mv > 0 {
			macos = fmt.Sprint(mv)
		}
		detected := map[string]string{}
		var det []sysOpt
		for _, vp := range []struct{ t, system, arch string }{{"arm", "macos", "arm"}, {"intel", "macos", "intel"},
			{"linux_arm", "linux", "arm"}, {"linux_intel", "linux", "intel"}} {
			osName := macos
			if vp.system == "linux" {
				osName = "linux"
			}
			d, err := cb.describeContent(p.src, osName, vp.arch, "")
			if err != nil || (vp.system == "macos" && d.DependsOnLinux) || (vp.system == "linux" && d.DependsOnMacOS) {
				continue
			}
			if a := d.archTypes(); len(a) > 0 && !contains(a, vp.arch) {
				continue
			}
			if d.Version == "" {
				continue
			}
			detected[vp.t] = d.Version
			det = append(det, sysOpt{osName, vp.arch, vp.t})
		}
		uniq := func(keys ...string) []string {
			var out []string
			for _, k := range keys {
				if v, ok := detected[k]; ok && !contains(out, v) {
					out = append(out, v)
				}
			}
			return out
		}
		mv, lv := uniq("arm", "intel"), uniq("linux_arm", "linux_intel")
		if len(mv) == 1 && len(lv) == 1 && mv[0] != lv[0] {
			platformSpecific = true
			opts = det
		}
	}
	for _, so := range opts {
		plat := bumpPlatform(so.os, so.arch)
		var cur string
		if p.f != nil {
			d := describeFormulaFileOn(p.f, p.src, plat)
			if d.Stable == nil {
				continue
			}
			cur = d.Stable.Version
			info.deprecated[so.key] = d.Depr
			info.livecheckDefined = d.LC
			info.throttled = d.ThrottleRate != nil || d.ThrottleDays != nil
		} else {
			osArg := plat.MacOSVersion
			if plat.OS == "linux" {
				osArg = "linux"
			} else if osArg == "" {
				osArg = macOSNewestSupported
			}
			d, err := (&caskBump{token: p.c.Token, full: p.name(true), tap: p.tap(), path: p.src}).describeContent(p.src, osArg, so.arch, "")
			if err != nil || d.Version == "" {
				continue
			}
			cur = d.Version
			info.deprecated[so.key] = d.deprecated()
			info.livecheckDefined = d.LivecheckDefined
			info.throttled = d.LivecheckThrottle != nil
		}
		latest, skipped, _ := b.livecheckResult(p, cur, plat)
		if skipped != "" {
			info.cooldownSkipped[so.key] = skipped
		}
		latestIsV := !isBumpMessage(latest)
		nv := ""
		switch {
		case (latestIsV && p.lcCompare(latest, cur) >= 0) || cur == "latest" || isBumpMessage(latest):
			nv = latest
		case info.repologyIsVersion && !info.livecheckDefined && version.Compare(info.repology, cur) > 0 && cur != "latest":
			nv = info.repology
		}
		if nv == "" && latestIsV {
			nv = latest
		}
		if nv == "" && info.repologyIsVersion && !info.livecheckDefined {
			nv = info.repology
		}
		info.current[so.key] = cur
		if nv != "" {
			info.newV[so.key] = nv
		}
	}
	switch {
	case platformSpecific:
		for _, m := range []map[string]string{info.newV, info.cooldownSkipped} {
			var vals []string
			for _, v := range m {
				vals = append(vals, v)
			}
			if len(vals) != len(opts) || len(uniqStrings(vals)) != 1 {
				continue
			}
			for k := range m {
				delete(m, k)
			}
			m["general"] = vals[0]
		}
	case withBlocks && len(info.current) == 1:
		for k, v := range info.current {
			info.current = map[string]string{"general": v}
			nv, ok := info.newV[k]
			info.newV = map[string]string{}
			if ok {
				info.newV["general"] = nv
			}
			cs, ok := info.cooldownSkipped[k]
			info.cooldownSkipped = map[string]string{}
			if ok {
				info.cooldownSkipped["general"] = cs
			}
		}
	default:
		for _, m := range []map[string]string{info.current, info.newV, info.cooldownSkipped} {
			if m["arm"] != "" && m["arm"] == m["intel"] {
				v := m["arm"]
				for k := range m {
					delete(m, k)
				}
				m["general"] = v
			}
		}
	}
	if len(info.newV) == 0 {
		info.newV = map[string]string{"general": "unable to get versions"}
	}
	info.multiple, info.newerThan = compareBumpVersions(p, info.current, info.newV)
	if !info.multiple["current"] {
		if _, ok := info.deprecated["general"]; !ok {
			info.deprecated = map[string]bool{"general": info.deprecated["arm"] || info.deprecated["intel"] ||
				info.deprecated["linux_arm"] || info.deprecated["linux_intel"]}
		}
	}
	if p.f != nil {
		if ng, cg := info.newV["general"], info.current["general"]; ng != "" && !isBumpMessage(ng) && cg != "" && version.Compare(ng, cg) > 0 {
			info.resources = b.collectResourceVersions(p, ng)
		}
	}
	allNewer := len(info.newerThan) > 0
	for _, v := range info.newerThan {
		if !v {
			allNewer = false
		}
	}
	if !b.noPRs && !allNewer {
		prVersion := ""
		for _, t := range []string{"arm", "intel", "linux_arm", "linux_intel", "general"} {
			c := info.newV[t]
			if c != "" && !isBumpMessage(c) && c != info.current[t] {
				prVersion = c
				break
			}
		}
		if prVersion != "" {
			info.duplicatePRs = b.retrievePRs(p, "", prVersion)
			if info.duplicatePRs == "" {
				info.openPRs = b.retrievePRs(p, "open", "")
			}
		}
	}
	return info
}

// collectResourceVersions is collect_resource_versions.
func (b *bumpRunner) collectResourceVersions(p bumpPkg, latest string) []bumpResourceInfo {
	d := describeFormulaFile(p.f, p.src)
	if d.Stable == nil {
		return nil
	}
	var out []bumpResourceInfo
	var lcResults map[string]map[string]any
	for _, r := range d.Stable.Resources {
		if !r.Livecheck {
			continue
		}
		if r.LCFormula == ":parent" {
			out = append(out, bumpResourceInfo{name: r.Name, current: r.Version, latest: latest, hasLatest: true,
				outdated: version.Compare(r.Version, latest) < 0, newerThan: version.Compare(r.Version, latest) > 0})
			continue
		}
		if lcResults == nil {
			lcResults = map[string]map[string]any{}
			o, _, err := runLivecheckPackage(p.lc(), brewfile.LivecheckOptions{JSON: true, CheckResources: true, Quiet: true})
			if err == nil {
				var m map[string]any
				_ = json.Unmarshal([]byte(o), &m)
				for _, x := range anyList(m["resources"]) {
					if rm, _ := x.(map[string]any); rm != nil {
						lcResults[fmt.Sprint(rm["resource"])] = rm
					}
				}
			}
		}
		rm := lcResults[r.Name]
		if rm == nil || rm["status"] == "error" {
			out = append(out, bumpResourceInfo{name: r.Name, current: r.Version})
			continue
		}
		if rm["status"] == "skipped" {
			continue
		}
		v, _ := rm["version"].(map[string]any)
		if v == nil {
			continue
		}
		out = append(out, bumpResourceInfo{name: r.Name, current: fmt.Sprint(v["current"]), latest: fmt.Sprint(v["latest"]),
			hasLatest: v["latest"] != nil, outdated: v["outdated"] == true, newerThan: v["newer_than_upstream"] == true})
	}
	return out
}

func (b *bumpRunner) display(p bumpPkg, name string, repos []map[string]any, ambiguous bool) {
	info := b.retrieveVersions(p, repos)
	equal := len(info.current) == len(info.newV)
	for k, v := range info.current {
		if info.newV[k] != v {
			equal = false
		}
	}
	allNewer := len(info.newerThan) > 0
	for _, v := range info.newerThan {
		if !v {
			allNewer = false
		}
	}
	cooldown := ""
	for _, v := range info.cooldownSkipped {
		if cooldown == "" || p.lcCompare(v, cooldown) > 0 {
			cooldown = v
		}
	}
	titleName := name
	if ambiguous {
		titleName += " (cask)"
	}
	title := titleName
	if (info.repology == info.current["general"] || !info.repologyIsVersion) && equal {
		if cooldown != "" {
			title = titleName + " " + ui.Paint(ui.ColorOut, "33", "has a new version in release cooldown")
		} else {
			title = titleName + " " + ui.Paint(ui.ColorOut, "32", "is up to date!")
		}
	}
	pad := "\n                          "
	var curText, newText string
	switch {
	case info.multiple["current"] && (info.current["linux_arm"] != "" || info.current["linux_intel"] != ""):
		var l []string
		for _, t := range []string{"arm", "intel", "linux_arm", "linux_intel"} {
			if v := info.current[t]; v != "" {
				l = append(l, fmt.Sprintf("%s: %s%s", strings.ReplaceAll(t, "_", " "), v, info.notes(t)))
			}
		}
		curText = strings.Join(l, pad)
	case info.multiple["current"]:
		a, i := info.current["arm"], info.current["intel"]
		if a == "" {
			a = info.current["general"]
		}
		if i == "" {
			i = info.current["general"]
		}
		curText = fmt.Sprintf("arm:   %s%s%sintel: %s%s", a, info.notes("arm"), pad, i, info.notes("intel"))
	default:
		curText = info.current["general"] + info.notes("general")
	}
	switch {
	case info.multiple["new"] && (info.newV["linux_arm"] != "" || info.newV["linux_intel"] != ""):
		var l []string
		for _, t := range []string{"arm", "intel", "linux_arm", "linux_intel"} {
			if v := info.newV[t]; v != "" {
				l = append(l, fmt.Sprintf("%s: %s", strings.ReplaceAll(t, "_", " "), v))
			}
		}
		newText = strings.Join(l, pad)
	case info.multiple["new"] && info.newV["arm"] != "" && info.newV["intel"] != "":
		newText = "arm:   " + info.newV["arm"] + pad + "intel: " + info.newV["intel"]
	default:
		newText = info.newV["general"]
	}
	latestText := newText
	if cooldown != "" {
		latestText = cooldown + " (released less than 1 day ago)"
	} else if info.throttled {
		latestText += " (throttled)"
	}
	ui.Ohai("%s", title)
	fmt.Printf("Current %s  %s\nLatest livecheck version: %s\n", info.versionName, curText, latestText)
	if cooldown != "" {
		fmt.Printf("Bump-ready version:       %s\n", newText)
	}
	if !b.skipRepology(p, info) {
		fmt.Printf("Latest Repology version:  %s\n", info.repology)
	}
	var outdatedSynced []string
	if p.f != nil {
		outdatedSynced = bumpSyncedWith(p.f, info.newV["general"])
		if !b.o.Has("bump-synced") && len(outdatedSynced) > 0 {
			fmt.Printf("Version syncing:          %s version should be kept in sync with\n                          %s.\n", titleName, strings.Join(outdatedSynced, ", "))
		}
	}
	if len(info.resources) > 0 {
		fmt.Println("Resources with livecheck:")
	}
	for _, rv := range info.resources {
		var status string
		switch {
		case !rv.hasLatest:
			status = ui.Paint(ui.ColorOut, "31", "unable to get versions")
		case rv.newerThan:
			status = ui.Paint(ui.ColorOut, "31", rv.current) + " -> " + rv.latest + newerThanUpstreamMsg
		case rv.outdated:
			status = rv.current + " -> " + ui.Paint(ui.ColorOut, "32", rv.latest)
		default:
			status = rv.current + " -> " + rv.latest
		}
		fmt.Printf("  %s: %s\n", rv.name, status)
	}
	if !b.noPRs && !isBumpMessage(info.newV["general"]) && !equal && !allNewer {
		dup, open := "none", ""
		switch {
		case info.duplicatePRs != "":
			dup = info.duplicatePRs
		case info.openPRs != "":
			open = info.openPRs
		default:
			open = "none"
		}
		fmt.Printf("Duplicate pull requests:  %s\n", dup)
		if open != "" {
			fmt.Printf("Open bump pull requests:  %s\n", open)
		}
	}
	if (!b.openPR && b.writePRTo == "") || isBumpMessage(info.newV["general"]) || allNewer {
		return
	}
	if ghTooManyOpenPRs(p.tap()) {
		ui.Odie("You have too many PRs open: close or merge some first!")
	}
	if info.repologyIsVersion && info.current["general"] != "" && info.newV["general"] != "" &&
		version.Compare(info.repology, info.current["general"]) > 0 && version.Compare(info.repology, info.newV["general"]) > 0 && info.livecheckDefined {
		fmt.Printf("%s was not bumped to the Repology version because it has a `livecheck` block.\n", titleName)
	}
	if equal || (info.newV["general"] == "" && !info.multiple["new"]) {
		return
	}
	if info.duplicatePRs != "" || info.openPRs != "" {
		return
	}
	versionArgs := b.versionArgs(p, info, name)
	if len(versionArgs) == 0 {
		return
	}
	a := append(append([]string{"bump-" + info.kind + "-pr", name}, versionArgs...), "--no-browse", "--message=Created by `brew bump`")
	if b.writePRTo != "" {
		a = append(a, "--write-pr-to="+b.writePRTo)
	}
	if b.o.Has("no-fork") {
		a = append(a, "--no-fork")
	}
	if b.o.Has("bump-synced") && len(outdatedSynced) > 0 {
		a = append(a, "--bump-synced="+strings.Join(outdatedSynced, ","))
	}
	if info.kind == "formula" && len(info.resources) > 0 {
		var rd []om
		for _, rv := range info.resources {
			var lat any
			if rv.hasLatest {
				lat = rv.latest
			}
			rd = append(rd, om{{"name", rv.name}, {"current_version", rv.current}, {"latest_version", lat}})
		}
		j, _ := json.Marshal(rd)
		a = append(a, "--resource-versions="+string(j))
	}
	if runSelf(a...) != 0 {
		ui.SetFailed()
	}
}

func (b *bumpRunner) versionArgs(p bumpPkg, info *bumpVersionInfo, name string) []string {
	var out []string
	flag := func(t string) string { return "--version-" + strings.ReplaceAll(t, "_", "-") }
	switch {
	case info.multiple["new"]:
		for _, t := range versionTypes[1:] {
			nv := info.newV[t]
			if nv == "" || isBumpMessage(nv) {
				continue
			}
			cv := info.current["general"]
			if info.multiple["current"] {
				cv = info.current[t]
			}
			if cv == "" || p.lcCompare(nv, cv) <= 0 {
				continue
			}
			out = append(out, flag(t)+"="+nv)
		}
	case info.multiple["current"]:
		if ng := info.newV["general"]; ng != "" && !isBumpMessage(ng) {
			for _, t := range versionTypes[1:] {
				cv := info.current[t]
				if cv == "" || p.lcCompare(ng, cv) <= 0 {
					continue
				}
				out = append(out, flag(t)+"="+ng)
			}
		}
		if len(out) == 0 {
			ui.Opoo("`%s` needs to be manually updated using one version", name)
		}
	case info.newV["general"] != "":
		out = append(out, "--version="+info.newV["general"])
	}
	return out
}

func (b *bumpRunner) skipRepology(p bumpPkg, info *bumpVersionInfo) bool {
	if !b.repology {
		return true
	}
	if os.Getenv("CI") != "" && (b.openPR || b.writePRTo != "") && info.livecheckDefined {
		return true
	}
	return p.f != nil && strings.Contains(p.f.Name, "@")
}

// bumpSyncedWith is synced_with.
func bumpSyncedWith(f *homebrew.Formula, newV string) []string {
	m := loadTapMeta(map[bool]string{true: "homebrew/core", false: f.Tap}[f.Tap == ""])
	var out []string
	for _, group := range m.synced {
		if !contains(group, f.Name) {
			continue
		}
		for _, n := range group {
			g := homebrew.LookupFormula(n)
			if g == nil || g.Name == f.Name {
				continue
			}
			if g.Versions.Stable != newV {
				out = append(out, g.Name)
			}
		}
	}
	return out
}

// skipIneligible is skip_ineligible_package!.
func (b *bumpRunner) skipIneligible(p bumpPkg) bool {
	skip, name, text := false, "", ""
	if p.f != nil {
		disabled := p.f.Disabled && !hasEnabledVariation(p.f)
		skip = disabled || (p.f.Versions.Stable == "" && p.f.Versions.Head != "")
		name = p.f.Name
		status := "HEAD-only"
		if disabled {
			status = "disabled"
		}
		text = "Formula is " + status + " so not accepting updates.\n"
	} else {
		disabled := p.cdesc != nil && p.cdesc.disabled()
		v := ""
		if p.cdesc != nil {
			v = p.cdesc.Version
		}
		skip = disabled || v == "" || v == "latest"
		name = p.c.Token
		switch {
		case disabled:
			text = "Cask is disabled so not accepting updates.\n"
		case v == "":
			text = "Cask has no version for the current platform so `brew bump` cannot check it.\n"
		default:
			text = "Cask uses `version :latest` so `brew bump` cannot check it.\n"
		}
	}
	if !skip && !tapAllowBump(p.tap(), name) {
		skip = true
		text = strings.Fields(text)[0] + " is autobumped so will have bump PRs opened by BrewTestBot every ~3 hours.\n"
	}
	if !skip {
		return false
	}
	ui.Ohai("%s", name)
	fmt.Print(text)
	return true
}

func cmdBump(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if o.Has("eval-all") {
		ui.Odie("Calling `brew bump --eval-all` is disabled! Use the default trusted-tap behaviour instead.")
	}
	for _, p := range [][2]string{{"formula", "cask"}, {"tap", "installed"}, {"tap", "no-autobump"}, {"installed", "auto"},
		{"no-pull-requests", "open-pr"}, {"no-pull-requests", "write-pr-to"}, {"open-pr", "write-pr-to"}} {
		if o.Has(p[0]) && o.Has(p[1]) {
			ui.Odie("Options --%s and --%s are mutually exclusive.", p[0], p[1])
		}
	}
	for _, k := range []string{"prepare-prs", "commit-pr-from", "sign-pr"} {
		if o.Has(k) {
			ui.Odie("`brew bump --%s` is part of BrewTestBot's autobump workflow, which mise-brew does not run.", k)
		}
	}
	writePRTo, _ := o.Val("write-pr-to")
	onlyF, onlyC := o.Has("formula", "formulae"), o.Has("cask", "casks")
	if writePRTo != "" && !onlyF && !onlyC {
		ui.Odie("Invalid usage: `--write-pr-to` requires `--formula` or `--cask`.")
	}
	homebrew.EnsureAPI()
	b := &bumpRunner{o: o, repology: o.Has("repology"), noPRs: o.Has("no-pull-requests"), openPR: o.Has("open-pr"), writePRTo: writePRTo}
	var pkgs []bumpPkg
	addF := func(f *homebrew.Formula) {
		if f == nil {
			return
		}
		src, err := formulaSource(f)
		if err != nil {
			return
		}
		pkgs = append(pkgs, bumpPkg{f: f, src: src})
	}
	addC := func(c *homebrew.Cask) {
		if c == nil {
			return
		}
		tap := c.Tap
		if tap == "" {
			tap = "homebrew/cask"
		}
		full := c.Token
		if tap != "homebrew/cask" {
			full = tap + "/" + c.Token
		}
		src, err := fetchSourceFile(sourceFor(full, Opts{flags: map[string]string{"cask": ""}}))
		if err != nil {
			return
		}
		d, _ := describeCaskFile(c.Token, full, tap, src, targetPlatform())
		pkgs = append(pkgs, bumpPkg{c: c, cdesc: d, src: src})
	}
	tapArgV, hasTap := o.Val("tap")
	switch {
	case o.Has("auto"):
		if !onlyF && !onlyC {
			ui.Odie("Invalid usage: `--formula` or `--cask` must be passed with `--auto`.")
		}
		if tapArgV == "" {
			ui.Odie("Invalid usage: `--tap=` must be passed with `--auto`.")
		}
		tap := tapArg(tapArgV)
		list := tapAutobumpList(tap)
		if len(list) == 0 {
			ui.Odie("Invalid usage: No autobumped %s found.", map[bool]string{true: "casks", false: "formulae"}[onlyC])
		}
		var synced []string
		if o.Has("bump-synced") && onlyF {
			for _, g := range loadTapMeta(tap).synced {
				if len(g) > 1 {
					synced = append(synced, g[1:]...)
				}
			}
		}
		for n := range list {
			if onlyC {
				addC(homebrew.LookupCask(tap + "/" + n))
			} else if !contains(synced, n) {
				addF(homebrew.LookupFormula(tap + "/" + n))
			}
		}
	case hasTap:
		tap := tapArg(tapArgV)
		if homebrew.OfficialTap(tap) {
			ui.Odie("Invalid usage: `--tap` requires `--auto` for official taps.")
		}
		if ti := homebrew.LoadTapIndex(tap); ti != nil {
			if !onlyC {
				for n := range ti.Formulae {
					addF(homebrew.LookupTapFormula(tap + "/" + n))
				}
			}
			if !onlyF {
				for n := range ti.Casks {
					addC(homebrew.LookupTapCask(tap + "/" + n))
				}
			}
		}
	case o.Has("installed"):
		if !onlyC {
			for _, n := range homebrew.InstalledFormulae() {
				addF(homebrew.LookupFormula(n))
			}
		}
		if !onlyF {
			for _, t := range homebrew.InstalledCasks() {
				addC(homebrew.LookupCask(t))
			}
		}
	case len(o.Pos) > 0:
		for _, n := range o.Pos {
			ref := resolvePackage(n, o)
			if ref.f != nil {
				addF(ref.f)
			} else if ref.c != nil {
				addC(ref.c)
			}
		}
	default:
		if !onlyC {
			for _, n := range homebrew.FormulaAPI.Names() {
				addF(homebrew.LookupFormula(n))
			}
		}
		if !onlyF {
			for _, n := range homebrew.CaskAPI.Names() {
				addC(homebrew.LookupCask(n))
			}
		}
	}
	if sw, ok := o.Val("start-with"); ok {
		var keep []bumpPkg
		for _, p := range pkgs {
			if strings.HasPrefix(p.name(false), sw) {
				keep = append(keep, p)
			}
		}
		pkgs = keep
	}
	sort.SliceStable(pkgs, func(i, j int) bool { return pkgs[i].name(false) < pkgs[j].name(false) })
	if o.Has("no-autobump") && len(o.Pos) == 0 {
		var keep []bumpPkg
		for _, p := range pkgs {
			if p.f != nil && onlyF && tapAutobumpList("homebrew/core")[p.f.Name] && p.tap() == "homebrew/core" {
				continue
			}
			if p.c != nil && onlyC && tapAutobumpList("homebrew/cask")[p.c.Token] && p.tap() == "homebrew/cask" {
				continue
			}
			keep = append(keep, p)
		}
		pkgs = keep
	}
	// ambiguity: a formula and a cask with the same (full) name
	count := map[string]int{}
	countFull := map[string]int{}
	for _, p := range pkgs {
		count[p.name(false)]++
		countFull[p.name(true)]++
	}
	for i, p := range pkgs {
		if i > 0 {
			fmt.Println()
		}
		if b.skipIneligible(p) {
			continue
		}
		ambiguousCask := !onlyF && !onlyC && p.c != nil && countFull[p.name(true)] > 1
		full := o.Has("full-name") || (!ambiguousCask && count[p.name(false)] > 1)
		name := p.name(full)
		var repos []map[string]any
		if !b.skipRepologyPre(p) {
			repos = repologySingle(name)
		}
		b.display(p, name, repos, ambiguousCask)
	}
	ui.ExitIfFailed()
}

// skipRepologyPre is skip_repology? before the livecheck block is known.
func (b *bumpRunner) skipRepologyPre(p bumpPkg) bool {
	if !b.repology {
		return true
	}
	return p.f != nil && strings.Contains(p.f.Name, "@")
}
