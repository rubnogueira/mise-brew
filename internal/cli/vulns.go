package cli

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/ui"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// `brew vulns` (cmd/vulns.rb with vulns/scanner.rb, identify.rb, osv.rb,
// vulnerability.rb, cvss.rb, output.rb, semver.rb and
// utils/github/patch_inclusion.rb).

// --- Homebrew::Semver ---------------------------------------------------------------

var semverRe = regexp.MustCompile(`\A(0|[1-9]\d*)(?:\.(0|[1-9]\d*))?(?:\.(0|[1-9]\d*))?` +
	`(?:-((?:0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9]\d*|\d*[A-Za-z-][0-9A-Za-z-]*))*))?` +
	`(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?\z`)

type semverParsed struct {
	core [3]int
	pre  []string
}

func semverParse(v string) *semverParsed {
	if len(v) > 256 {
		return nil
	}
	v = regexp.MustCompile(`(?i)\Av`).ReplaceAllString(strings.TrimSpace(v), "")
	m := semverRe.FindStringSubmatch(v)
	if m == nil {
		return nil
	}
	p := &semverParsed{}
	for i := 0; i < 3; i++ {
		p.core[i], _ = strconv.Atoi(m[i+1])
	}
	if m[4] != "" {
		p.pre = strings.Split(m[4], ".")
	}
	return p
}

// semverCompare is Semver.compare: ok is false when either is not semver.
func semverCompare(l, r string) (int, bool) {
	a, b := semverParse(l), semverParse(r)
	if a == nil || b == nil {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if a.core[i] != b.core[i] {
			if a.core[i] < b.core[i] {
				return -1, true
			}
			return 1, true
		}
	}
	switch {
	case len(a.pre) == 0 && len(b.pre) == 0:
		return 0, true
	case len(a.pre) == 0:
		return 1, true
	case len(b.pre) == 0:
		return -1, true
	}
	num := regexp.MustCompile(`\A\d+\z`)
	for i, lhs := range a.pre {
		if i >= len(b.pre) {
			return 1, true
		}
		rhs := b.pre[i]
		ln, rn := num.MatchString(lhs), num.MatchString(rhs)
		c := 0
		switch {
		case ln && !rn:
			c = -1
		case !ln && rn:
			c = 1
		case ln:
			x, _ := strconv.Atoi(lhs)
			y, _ := strconv.Atoi(rhs)
			c = cmpInt(x, y)
		default:
			c = strings.Compare(lhs, rhs)
		}
		if c != 0 {
			return c, true
		}
	}
	if len(a.pre) == len(b.pre) {
		return 0, true
	}
	return -1, true
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// --- Vulns::CVSS --------------------------------------------------------------------

var (
	cvssAV  = map[string]float64{"N": 0.85, "A": 0.62, "L": 0.55, "P": 0.2}
	cvssAC  = map[string]float64{"L": 0.77, "H": 0.44}
	cvssUI  = map[string]float64{"N": 0.85, "R": 0.62}
	cvssCIA = map[string]float64{"N": 0.0, "L": 0.22, "H": 0.56}
	cvssPRU = map[string]float64{"N": 0.85, "L": 0.62, "H": 0.27}
	cvssPRC = map[string]float64{"N": 0.85, "L": 0.68, "H": 0.50}
)

func cvssBaseScore(vector string) (float64, bool) {
	parts := strings.Split(vector, "/")
	if len(parts) == 0 || (parts[0] != "CVSS:3.0" && parts[0] != "CVSS:3.1") {
		return 0, false
	}
	m := map[string]string{}
	for _, p := range parts[1:] {
		kv := strings.SplitN(p, ":", 2)
		if len(kv) == 2 {
			m[kv[0]] = kv[1]
		} else {
			m[kv[0]] = ""
		}
	}
	for _, k := range []string{"AV", "AC", "PR", "UI", "S", "C", "I", "A"} {
		if _, ok := m[k]; !ok {
			return 0, false
		}
	}
	_, okAV := cvssAV[m["AV"]]
	_, okAC := cvssAC[m["AC"]]
	_, okPR := cvssPRU[m["PR"]]
	_, okUI := cvssUI[m["UI"]]
	_, okC := cvssCIA[m["C"]]
	_, okI := cvssCIA[m["I"]]
	_, okA := cvssCIA[m["A"]]
	if !(okAV && okAC && okPR && okUI && okC && okI && okA && (m["S"] == "U" || m["S"] == "C")) {
		return 0, false
	}
	changed := m["S"] == "C"
	pr := cvssPRU[m["PR"]]
	if changed {
		pr = cvssPRC[m["PR"]]
	}
	iss := 1 - ((1 - cvssCIA[m["C"]]) * (1 - cvssCIA[m["I"]]) * (1 - cvssCIA[m["A"]]))
	impact := 6.42 * iss
	if changed {
		impact = (7.52 * (iss - 0.029)) - (3.25 * math.Pow(iss-0.02, 15))
	}
	if impact <= 0 {
		return 0, true
	}
	raw := impact + 8.22*cvssAV[m["AV"]]*cvssAC[m["AC"]]*pr*cvssUI[m["UI"]]
	if changed {
		raw *= 1.08
	}
	raw = math.Min(raw, 10.0)
	// round_up
	i := int64(math.Round(raw * 100000))
	if i%10000 == 0 {
		return float64(i) / 100000.0, true
	}
	return float64(i/10000+1) / 10.0, true
}

func cvssSeverity(vector string) string {
	s, ok := cvssBaseScore(vector)
	if !ok {
		return ""
	}
	switch {
	case s >= 9.0:
		return "critical"
	case s >= 7.0:
		return "high"
	case s >= 4.0:
		return "medium"
	case s > 0.0:
		return "low"
	}
	return ""
}

// --- Vulns::Vulnerability -----------------------------------------------------------

type osvVuln struct {
	ID       string
	Summary  *string
	Aliases  []string
	Affected []map[string]any
	severity string
}

var severityLevel = map[string]int{"critical": 4, "high": 3, "medium": 2, "low": 1}

func newOSVVuln(data map[string]any) *osvVuln {
	v := &osvVuln{ID: fmt.Sprint(data["id"])}
	if s, ok := data["summary"].(string); ok {
		v.Summary = &s
	}
	for _, a := range anyList(data["aliases"]) {
		v.Aliases = append(v.Aliases, fmt.Sprint(a))
	}
	for _, a := range anyList(data["affected"]) {
		if m, ok := a.(map[string]any); ok {
			v.Affected = append(v.Affected, m)
		}
	}
	v.severity = v.extractSeverity(data)
	return v
}

func anyList(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case nil:
		return nil
	}
	return []any{v}
}

func normSeverity(v any) string {
	s, _ := v.(string)
	switch strings.ToLower(s) {
	case "critical":
		return "critical"
	case "high":
		return "high"
	case "medium", "moderate":
		return "medium"
	case "low":
		return "low"
	}
	return ""
}

func vdig(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

func (v *osvVuln) extractSeverity(data map[string]any) string {
	prio := map[string]int{"CVSS_V4": 4, "CVSS_V3": 3, "CVSS_V2": 2}
	var entries []map[string]any
	for _, s := range anyList(data["severity"]) {
		if m, ok := s.(map[string]any); ok {
			if _, ok := prio[fmt.Sprint(m["type"])]; ok {
				entries = append(entries, m)
			}
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return prio[fmt.Sprint(entries[i]["type"])] > prio[fmt.Sprint(entries[j]["type"])]
	})
	for _, e := range entries {
		score := ""
		if e["score"] != nil {
			score = fmt.Sprint(e["score"])
		}
		if s := cvssSeverity(score); s != "" {
			return s
		}
	}
	if s := normSeverity(vdig(data, "database_specific", "severity")); s != "" {
		return s
	}
	for _, aff := range v.Affected {
		if s := normSeverity(vdig(aff, "ecosystem_specific", "severity")); s != "" {
			return s
		}
		if s := normSeverity(vdig(aff, "database_specific", "severity")); s != "" {
			return s
		}
	}
	return ""
}

func (v *osvVuln) severityDisplay() string {
	if v.severity == "" {
		return "UNKNOWN"
	}
	return strings.ToUpper(v.severity)
}

func (v *osvVuln) level() int { return severityLevel[v.severity] }

func (v *osvVuln) identifiers() []string { return uniqStrings(append([]string{v.ID}, v.Aliases...)) }

func (v *osvVuln) fixedVersions() []string {
	var out []string
	for _, aff := range v.Affected {
		for _, r := range anyList(aff["ranges"]) {
			rm, _ := r.(map[string]any)
			for _, e := range anyList(rm["events"]) {
				em, _ := e.(map[string]any)
				if f, ok := em["fixed"]; ok && f != nil {
					out = append(out, fmt.Sprint(f))
				}
			}
		}
	}
	return uniqStrings(out)
}

var vPrefixRe = regexp.MustCompile(`(?i)\Av`)

func normalizeVulnVersion(s string) string {
	if len(s) >= 2 && strings.EqualFold(s[:2], "vv") {
		return s
	}
	return vPrefixRe.ReplaceAllString(s, "")
}

func (v *osvVuln) listsVersion(versions ...string) bool {
	var targets []string
	for _, x := range versions {
		targets = append(targets, normalizeVulnVersion(x))
	}
	for _, e := range v.Affected {
		for _, x := range anyList(e["versions"]) {
			if contains(targets, normalizeVulnVersion(fmt.Sprint(x))) {
				return true
			}
		}
	}
	return false
}

// gitFixCommits is Vulnerability#git_fix_commits: one list of fix commits per
// GIT range of repoURL, or none when any range is not a simple one.
func (v *osvVuln) gitFixCommits(repoURL string) [][]string {
	var out [][]string
	sha := regexp.MustCompile(`\A[0-9a-fA-F]{40}\z`)
	for _, entry := range v.Affected {
		ranges := anyList(entry["ranges"])
		if len(ranges) == 0 {
			return nil
		}
		for _, r := range ranges {
			rm, _ := r.(map[string]any)
			if fmt.Sprint(rm["type"]) != "GIT" {
				return nil
			}
			repo := strings.TrimSuffix(strings.TrimSuffix(fmt.Sprint(rm["repo"]), "/"), ".git")
			if !strings.EqualFold(repo, repoURL) {
				return nil
			}
			var intro, fixes []map[string]any
			for _, e := range anyList(rm["events"]) {
				em, _ := e.(map[string]any)
				if _, ok := em["introduced"]; ok {
					intro = append(intro, em)
				} else {
					fixes = append(fixes, em)
				}
			}
			if len(intro) != 1 || len(fixes) == 0 {
				return nil
			}
			var commits []string
			for _, f := range fixes {
				s, ok := f["fixed"].(string)
				if !ok || !sha.MatchString(s) {
					return nil
				}
				commits = append(commits, s)
			}
			out = append(out, commits)
		}
	}
	return out
}

type vulnInterval struct {
	lower, upper   *string
	upperInclusive bool
	fix            *string
}

func strp(s string) *string { return &s }

func vulnIntervals(events []any) []vulnInterval {
	var out []vulnInterval
	var lower *string
	for _, e := range events {
		em, _ := e.(map[string]any)
		if intro, ok := em["introduced"]; ok && intro != nil {
			if lower != nil {
				out = append(out, vulnInterval{lower: lower})
			}
			n := normalizeVulnVersion(fmt.Sprint(intro))
			lower = nil
			if n != "0" {
				lower = strp(n)
			}
		} else if fixed, ok := em["fixed"]; ok && fixed != nil {
			n := normalizeVulnVersion(fmt.Sprint(fixed))
			out = append(out, vulnInterval{lower: lower, upper: strp(n), fix: strp(n)})
			lower = nil
		} else if last, ok := em["last_affected"]; ok && last != nil {
			n := normalizeVulnVersion(fmt.Sprint(last))
			out = append(out, vulnInterval{lower: lower, upper: strp(n), upperInclusive: true})
			lower = nil
		} else if limit, ok := em["limit"]; ok && limit != nil {
			l := fmt.Sprint(limit)
			var upper *string
			if l != "*" {
				upper = strp(normalizeVulnVersion(l))
			}
			out = append(out, vulnInterval{lower: lower, upper: upper})
			lower = nil
		}
	}
	if lower != nil || len(out) == 0 {
		out = append(out, vulnInterval{lower: lower})
	}
	return out
}

// inIntervalStrict is in_interval_strict?: -1 for uncomparable (nil).
func inIntervalStrict(target string, iv vulnInterval) int {
	above, below := true, true
	if iv.lower != nil {
		c, ok := semverCompare(target, *iv.lower)
		if !ok {
			return -1
		}
		above = c >= 0
	}
	if iv.upper != nil {
		c, ok := semverCompare(target, *iv.upper)
		if !ok {
			return -1
		}
		if iv.upperInclusive {
			below = c <= 0
		} else {
			below = c < 0
		}
	}
	if above && below {
		return 1
	}
	return 0
}

func (v *osvVuln) affectsVersion(ver string) bool {
	if len(v.Affected) == 0 || v.listsVersion(ver) {
		return true
	}
	target := normalizeVulnVersion(ver)
	checkable := false
	for _, e := range v.Affected {
		if len(anyList(e["versions"])) > 0 {
			checkable = true
		}
	}
	for _, aff := range v.Affected {
		for _, r := range anyList(aff["ranges"]) {
			rm, _ := r.(map[string]any)
			if fmt.Sprint(rm["type"]) != "SEMVER" {
				return true
			}
			checkable = true
			events := anyList(rm["events"])
			if len(events) == 0 {
				continue
			}
			for _, iv := range vulnIntervals(events) {
				if inIntervalStrict(target, iv) != 0 { // permissive: uncomparable counts
					return true
				}
			}
		}
	}
	return !checkable
}

func blankStr(s *string) bool { return s == nil || strings.TrimSpace(*s) == "" }

func fixMatches(fixType string, isGit bool) bool {
	return (fixType == "patch" && isGit) || (fixType == "released" && !isGit) || fixType == "any"
}

func (v *osvVuln) nonSemverFix(target string, r map[string]any, fixType string) bool {
	events := anyList(r["events"])
	if len(events) == 0 {
		return false
	}
	isGit := fmt.Sprint(r["type"]) == "GIT"
	uncomparable := false
	for _, iv := range vulnIntervals(events) {
		res := inIntervalStrict(target, iv)
		if res == -1 {
			uncomparable = true
			continue
		}
		if res == 0 {
			continue
		}
		if blankStr(iv.fix) {
			return false
		}
		return fixMatches(fixType, isGit)
	}
	if !uncomparable {
		return false
	}
	last, _ := events[len(events)-1].(map[string]any)
	f, ok := last["fixed"]
	if !ok {
		return false
	}
	fs := ""
	if f != nil {
		fs = fmt.Sprint(f)
	}
	if strings.TrimSpace(fs) == "" {
		return false
	}
	return fixMatches(fixType, isGit)
}

func normRepo(s string) string {
	s = strings.TrimSuffix(strings.ToLower(s), "/")
	return strings.TrimSuffix(strings.TrimSuffix(s, ".git"), "/")
}

func (v *osvVuln) entryRelevant(aff map[string]any, repoURL string) bool {
	if repoURL == "" {
		return true
	}
	var git []map[string]any
	for _, r := range anyList(aff["ranges"]) {
		if rm, _ := r.(map[string]any); rm != nil && fmt.Sprint(rm["type"]) == "GIT" {
			git = append(git, rm)
		}
	}
	if len(git) > 0 {
		for _, r := range git {
			rr := ""
			if r["repo"] != nil {
				rr = normRepo(fmt.Sprint(r["repo"]))
			}
			if rr == "" || rr == normRepo(repoURL) {
				return true
			}
		}
		return false
	}
	eco, _ := vdig(aff, "package", "ecosystem").(string)
	return strings.TrimSpace(eco) == "" || eco == "GIT"
}

func (v *osvVuln) fixAvailable(ver, repoURL, fixType string) bool {
	if len(v.Affected) == 0 {
		return false
	}
	target := normalizeVulnVersion(ver)
	for _, aff := range v.Affected {
		if !v.entryRelevant(aff, repoURL) {
			continue
		}
		var semverR, other []map[string]any
		for _, r := range anyList(aff["ranges"]) {
			rm, _ := r.(map[string]any)
			if fmt.Sprint(rm["type"]) == "SEMVER" {
				semverR = append(semverR, rm)
			} else {
				other = append(other, rm)
			}
		}
		matched := false
		for _, x := range anyList(aff["versions"]) {
			if normalizeVulnVersion(fmt.Sprint(x)) == target {
				matched = true
			}
		}
		if len(other) > 0 {
			matched = true
		}
		semverMatched, fixFound := false, false
		for _, r := range semverR {
			for _, iv := range vulnIntervals(anyList(r["events"])) {
				if inIntervalStrict(target, iv) != 1 {
					continue
				}
				semverMatched = true
				if blankStr(iv.fix) {
					continue
				}
				if fixType != "patch" {
					fixFound = true
				}
			}
		}
		if !(matched || semverMatched) {
			continue
		}
		if fixFound {
			return true
		}
		for _, r := range other {
			if v.nonSemverFix(target, r, fixType) {
				return true
			}
		}
	}
	return false
}

// --- Vulns::OSV ---------------------------------------------------------------------

const osvAPI = "https://api.osv.dev/v1"

func osvRequest(u string, extra ...string) map[string]any {
	args := append([]string{"--disable", "--fail", "--location", "--silent", "--show-error", "--write-out", "\n%{http_code}",
		"--connect-timeout", "15", "--max-time", "60", "--retry-max-time", "120", "--user-agent", homebrewCurlUA()}, extra...)
	cmd := exec.Command("curl", append(args, u)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	s := string(out)
	body := s
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		body = s[:i]
	}
	if err != nil {
		ui.Odie("OSV API request to %s failed (curl exit %d): %s", u, exitCode(err), stderr.String())
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		ui.Odie("Invalid JSON from OSV API at %s: %v", u, err)
	}
	return m
}

type osvQuery struct{ ecosystem, name, version string }

func osvQueryBatch(pkgs []osvQuery) [][]map[string]any {
	results := make([][]map[string]any, len(pkgs))
	for off := 0; off < len(pkgs); off += 1000 {
		end := min(off+1000, len(pkgs))
		type pend struct {
			slot  int
			query map[string]any
		}
		var pending []pend
		for i, p := range pkgs[off:end] {
			q := map[string]any{"package": map[string]any{"name": p.name, "ecosystem": p.ecosystem}}
			if p.version != "" {
				q["version"] = p.version
			}
			pending = append(pending, pend{off + i, q})
		}
		for page := 1; len(pending) > 0; page++ {
			if page > 100 {
				ui.Odie("OSV API returned more than 100 pages for a querybatch; aborting")
			}
			var qs []map[string]any
			for _, p := range pending {
				qs = append(qs, p.query)
			}
			payload, _ := json.Marshal(map[string]any{"queries": qs})
			resp := osvRequest(osvAPI+"/querybatch", "--json", string(payload), "--request", "POST")
			batch, ok := resp["results"].([]any)
			if !ok || len(batch) != len(pending) {
				got := "nil"
				if ok {
					got = strconv.Itoa(len(batch))
				}
				ui.Odie("OSV API querybatch: expected %d results, got %s", len(pending), got)
			}
			var next []pend
			for i, r := range batch {
				rm, _ := r.(map[string]any)
				e := pending[i]
				for _, v := range anyList(rm["vulns"]) {
					if vm, ok := v.(map[string]any); ok {
						results[e.slot] = append(results[e.slot], vm)
					}
				}
				if tok, _ := rm["next_page_token"].(string); tok != "" {
					q := map[string]any{}
					for k, v := range e.query {
						q[k] = v
					}
					q["page_token"] = tok
					next = append(next, pend{e.slot, q})
				}
			}
			pending = next
		}
	}
	return results
}

// --- Vulns::Identify (the parts the scanner uses) -----------------------------------

var (
	twoSegment = `/([^/]+/[^/]+)`
	gitlabPath = `/((?:[^/-][^/]*|-[^/]+)(?:/[^/]+)+?)(?:\.git)?(?:/-/|/uploads/|/wikis/|/?$)`
	vulnForges = []struct{ host, path string }{{"github.com", twoSegment}, {"codeberg.org", twoSegment},
		{"gitlab.com", gitlabPath}, {"gitlab.gnome.org", gitlabPath}, {"gitlab.freedesktop.org", gitlabPath},
		{"invent.kde.org", gitlabPath}}
	vulnTagPatterns = []*regexp.Regexp{regexp.MustCompile(`/archive/refs/tags/([^/]+)\.tar\.gz$`),
		regexp.MustCompile(`/archive/refs/tags/([^/]+)\.zip$`), regexp.MustCompile(`/archive/([^/]+)\.tar\.gz$`),
		regexp.MustCompile(`/archive/([^/]+)\.zip$`), regexp.MustCompile(`/releases/download/([^/]+)/`),
		regexp.MustCompile(`/tarball/([^/]+)$`)}
	waybackPrefix = regexp.MustCompile(`\Ahttps?://web\.archive\.org/web/\d+[a-z_*]*/`)
	archiveExtRe  = regexp.MustCompile(`(?i)\.(?:tar\.gz|tar\.bz2|tar\.xz|tgz|zip|gem|crate|tar|nupkg)\z`)
)

// identifyRepoURL is Identify.repo_url.
func identifyRepoURL(urls ...string) string {
	for _, u := range urls {
		if u == "" {
			continue
		}
		u = waybackPrefix.ReplaceAllString(u, "")
		for _, f := range vulnForges {
			m := regexp.MustCompile(`\Ahttps?://` + regexp.QuoteMeta(f.host) + f.path).FindStringSubmatch(u)
			if m == nil {
				continue
			}
			p := m[1]
			if f.path == gitlabPath && (strings.HasPrefix(p, "-") || strings.HasPrefix(p, "api/")) {
				continue
			}
			p = strings.TrimSuffix(p, ".git")
			if f.host == "github.com" {
				p = strings.ToLower(p)
			}
			return "https://" + f.host + "/" + p
		}
	}
	return ""
}

func identifyTag(u string) string {
	if u == "" {
		return ""
	}
	for _, re := range vulnTagPatterns {
		if m := re.FindStringSubmatch(u); m != nil {
			return m[1]
		}
	}
	return ""
}

func versionedArchive(u, ver string) bool {
	base := filepath.Base(regexp.MustCompile(`[?#].*`).ReplaceAllString(u, ""))
	return archiveExtRe.MatchString(base) && version.Parse(base) == ver
}

// --- GitHub::PatchInclusion ---------------------------------------------------------

type patchInclusion struct {
	commits     map[string]string
	comparisons map[string]bool
	unavailable bool
}

func (p *patchInclusion) available() bool {
	return !p.unavailable && os.Getenv("HOMEBREW_NO_GITHUB_API") == ""
}

func (p *patchInclusion) includedInRef(repo, commit, ref string) (string, error) {
	if !p.available() {
		return "", nil
	}
	cu := "https://api.github.com/repos/" + repo + "/commits/" + url.QueryEscape(ref)
	if _, ok := p.commits[cu]; !ok {
		p.commits[cu] = ""
		b, err := homebrew.HttpGet(cu, "application/vnd.github+json")
		if err != nil {
			if strings.Contains(err.Error(), "rate limit") || strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "403") {
				p.unavailable = true
			}
			return "", err
		}
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		if s, ok := m["sha"].(string); ok && regexp.MustCompile(`\A[0-9a-fA-F]{40}\z`).MatchString(s) {
			p.commits[cu] = strings.ToLower(s)
		}
	}
	release := p.commits[cu]
	if release == "" {
		return "", nil
	}
	cmp := repo + "/compare/" + commit + "..." + release
	if _, ok := p.comparisons[cmp]; !ok {
		p.comparisons[cmp] = false
		b, err := homebrew.HttpGet("https://api.github.com/repos/"+cmp+"?per_page=1", "application/vnd.github+json")
		if err != nil {
			return "", err
		}
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		p.comparisons[cmp] = m["status"] == "ahead" || m["status"] == "identical"
	}
	if p.comparisons[cmp] {
		return release, nil
	}
	return "", nil
}

// --- Vulns::Scanner -----------------------------------------------------------------

type vulnTarget struct {
	repoURL, tag, version, sourceTag, revision string
	versionedArchive, fromSBOM, currentApplies bool
	releaseTagDone                             bool
	releaseTagValue                            string
}

func (t *vulnTarget) releaseTag() string {
	if t.sourceTag != "" {
		return t.sourceTag
	}
	if t.revision != "" {
		return t.tag
	}
	if !t.versionedArchive {
		return ""
	}
	if t.releaseTagDone {
		return t.releaseTagValue
	}
	t.releaseTagDone = true
	out, err := exec.Command("git", "ls-remote", "--tags", "--end-of-options", t.repoURL).Output()
	if err != nil {
		return ""
	}
	tags := map[string]bool{}
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		if len(f) == 2 && strings.HasPrefix(f[1], "refs/tags/") {
			tags[strings.TrimSuffix(strings.TrimPrefix(f[1], "refs/tags/"), "^{}")] = true
		}
	}
	var matches []string
	for _, c := range []string{t.tag, "v" + t.tag, "n" + t.tag, filepath.Base(t.repoURL) + "-" + t.tag} {
		if tags[c] && !contains(matches, c) {
			matches = append(matches, c)
		}
	}
	if len(matches) == 1 {
		t.releaseTagValue = matches[0]
	}
	return t.releaseTagValue
}

type vulnFinding struct {
	name, version, tag, repoURL string
	open, patched               []*osvVuln
}

type vulnResults struct {
	findings                    []vulnFinding
	checked                     int
	skipped, outdatedWithoutSBM []string
}

func (r vulnResults) anyOpen() bool {
	for _, f := range r.findings {
		if len(f.open) > 0 {
			return true
		}
	}
	return false
}

type vulnScanner struct {
	formulae      []*homebrew.Formula
	ignorePatches bool
	minLevel      int
	fixType       string
	targets       map[string]*vulnTarget
	pi            *patchInclusion
}

func sbomSource(prefix string) (string, string, bool) {
	b, err := os.ReadFile(filepath.Join(prefix, "sbom.spdx.json"))
	if err != nil {
		return "", "", false
	}
	var data struct {
		Packages []map[string]any `json:"packages"`
	}
	if json.Unmarshal(b, &data) != nil {
		return "", "", false
	}
	re := regexp.MustCompile(`\ASPDXRef-Archive-.*-src\z`)
	for _, p := range data.Packages {
		if !re.MatchString(fmt.Sprint(p["SPDXID"])) {
			continue
		}
		u, _ := p["downloadLocation"].(string)
		v, _ := p["versionInfo"].(string)
		if u == "NOASSERTION" {
			u = ""
		}
		if v == "NOASSERTION" {
			v = ""
		}
		if u == "" && v == "" {
			return "", "", false
		}
		return u, v, true
	}
	return "", "", false
}

func targetRepoURL(source, head, home string) string {
	u := identifyRepoURL(source, head, home)
	if u == "" && identifyTag(source) != "" {
		u = source
	}
	if u == "" {
		u = head
	}
	return u
}

func (s *vulnScanner) target(f *homebrew.Formula) *vulnTarget {
	full := homebrew.QualifiedFormulaName(f)
	if t, ok := s.targets[full]; ok {
		return t
	}
	t := s.buildTarget(f)
	s.targets[full] = t
	return t
}

func (s *vulnScanner) buildTarget(f *homebrew.Formula) *vulnTarget {
	stableURL, headURL, home := f.URLs.Stable.URL, f.URLs.Head.URL, f.Homepage
	var ver string
	current := true
	if kv := homebrew.CurrentVersion(f.Name); kv != "" {
		prefix := homebrew.KegPath(f.Name, kv)
		ver = strings.SplitN(kv, "_", 2)[0]
		current = kv == f.PkgVersion()
		if su, sv, ok := sbomSource(prefix); ok {
			repo := targetRepoURL(su, headURL, home)
			stag := identifyTag(su)
			tag := stag
			if tag == "" {
				tag = sv
			}
			if tag == "" {
				tag = ver
			}
			if repo != "" && tag != "" {
				return &vulnTarget{repoURL: repo, tag: tag, version: ver, currentApplies: current, fromSBOM: true,
					sourceTag: stag, versionedArchive: versionedArchive(su, tag)}
			}
		}
	} else {
		ver = f.Versions.Stable
	}
	repo := targetRepoURL(stableURL, headURL, home)
	stag := identifyTag(stableURL)
	if stag == "" {
		stag = f.URLs.Stable.Tag
	}
	tag := stag
	if tag == "" {
		tag = f.Versions.Stable
	}
	if repo == "" || tag == "" {
		return nil
	}
	return &vulnTarget{repoURL: repo, tag: tag, version: ver, sourceTag: stag, currentApplies: current,
		revision: f.URLs.Stable.Revision, versionedArchive: versionedArchive(stableURL, tag)}
}

func (s *vulnScanner) fixedInRelease(v *osvVuln, t *vulnTarget) bool {
	if !s.pi.available() {
		return false
	}
	m := regexp.MustCompile(`\Ahttps://github\.com/([\w.-]+/[\w.-]+)\z`).FindStringSubmatch(t.repoURL)
	if m == nil {
		return false
	}
	fixes := v.gitFixCommits(t.repoURL)
	if len(fixes) == 0 {
		return false
	}
	tag := t.releaseTag()
	if tag == "" || v.listsVersion(t.version, t.tag, tag) {
		return false
	}
	if t.revision != "" && !regexp.MustCompile(`\A[0-9a-fA-F]{40}\z`).MatchString(t.revision) {
		return false
	}
	ref := t.revision
	if ref == "" {
		ref = "refs/tags/" + tag
	}
	for _, alts := range fixes {
		found := false
		for _, sha := range alts {
			r, err := s.pi.includedInRef(m[1], sha, ref)
			if err != nil {
				if s.pi.available() {
					ui.Odebug("Could not check %s against %s tag %s: %v", v.ID, t.repoURL, tag, err)
				} else {
					ui.Opoo("GitHub commit checks stopped. Findings with unverified fixes remain open.\n%v", err)
				}
				return false
			}
			if r != "" {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func resolvedPatchIDs(f *homebrew.Formula) []string {
	m := homebrew.FormulaRawMap(f)
	var out []string
	for _, p := range anyList(m["patches"]) {
		pm, _ := p.(map[string]any)
		for _, r := range anyList(pm["resolves"]) {
			rm, ok := r.(map[string]any)
			if ok && rm["type"] == "security" {
				id := strings.ToUpper(fmt.Sprint(rm["id"]))
				if !contains(out, id) {
					out = append(out, id)
				}
			}
		}
	}
	return out
}

func (s *vulnScanner) scan() vulnResults {
	var queryable []*homebrew.Formula
	var res vulnResults
	for _, f := range s.formulae {
		if s.target(f) != nil {
			queryable = append(queryable, f)
		} else {
			res.skipped = append(res.skipped, homebrew.QualifiedFormulaName(f))
		}
	}
	for _, f := range queryable {
		if t := s.target(f); !t.fromSBOM && !t.currentApplies {
			res.outdatedWithoutSBM = append(res.outdatedWithoutSBM, homebrew.QualifiedFormulaName(f))
		}
	}
	if len(queryable) == 0 {
		return res
	}
	var qs []osvQuery
	for _, f := range queryable {
		t := s.target(f)
		qs = append(qs, osvQuery{"GIT", t.repoURL, t.tag})
	}
	batch := osvQueryBatch(qs)
	for i, f := range queryable {
		t := s.target(f)
		if len(batch[i]) == 0 {
			continue
		}
		var vulns []*osvVuln
		for _, v := range s.fetch(batch[i]) {
			if v.affectsVersion(t.tag) && v.level() >= s.minLevel {
				vulns = append(vulns, v)
			}
		}
		filter := func(keep func(*osvVuln) bool) {
			var out []*osvVuln
			for _, v := range vulns {
				if keep(v) {
					out = append(out, v)
				}
			}
			vulns = out
		}
		switch s.fixType {
		case "released":
			filter(func(v *osvVuln) bool { return v.fixAvailable(t.tag, t.repoURL, "released") })
		case "patch":
			filter(func(v *osvVuln) bool { return v.fixAvailable(t.tag, t.repoURL, "patch") })
		case "any":
			filter(func(v *osvVuln) bool { return v.fixAvailable(t.tag, t.repoURL, "any") })
		case "none":
			filter(func(v *osvVuln) bool { return !v.fixAvailable(t.tag, t.repoURL, "any") })
		case "unreleased":
			filter(func(v *osvVuln) bool { return !v.fixAvailable(t.tag, t.repoURL, "released") })
		}
		if t.fromSBOM || homebrew.CurrentVersion(f.Name) == "" {
			filter(func(v *osvVuln) bool { return !s.fixedInRelease(v, t) })
		}
		if len(vulns) == 0 {
			continue
		}
		open, patched := vulns, []*osvVuln(nil)
		if s.ignorePatches && t.currentApplies {
			if resolved := resolvedPatchIDs(f); len(resolved) > 0 {
				open = nil
				for _, v := range vulns {
					hit := false
					for _, id := range v.identifiers() {
						if contains(resolved, strings.ToUpper(id)) {
							hit = true
						}
					}
					if hit {
						patched = append(patched, v)
					} else {
						open = append(open, v)
					}
				}
			}
		}
		if len(open) == 0 && len(patched) == 0 {
			continue
		}
		res.findings = append(res.findings, vulnFinding{homebrew.QualifiedFormulaName(f), t.version, t.tag, t.repoURL, open, patched})
	}
	res.checked = len(queryable)
	return res
}

// fetch is fetch_vulnerabilities: the full records, 15 at a time.
func (s *vulnScanner) fetch(ids []map[string]any) []*osvVuln {
	out := make([]*osvVuln, len(ids))
	for start := 0; start < len(ids); start += 15 {
		var wg sync.WaitGroup
		for i := start; i < min(start+15, len(ids)); i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				out[i] = newOSVVuln(osvRequest(osvAPI + "/vulns/" + url.PathEscape(fmt.Sprint(ids[i]["id"]))))
			}(i)
		}
		wg.Wait()
	}
	return out
}

// --- Vulns::Output ------------------------------------------------------------------

var (
	osc7  = regexp.MustCompile("\x1b\\][^\a\x1b]*(?:\a|\x1b\\\\)")
	osc8  = regexp.MustCompile("\u009d[^\a\u009c]*(?:\a|\u009c)")
	csi7  = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]")
	csi8  = regexp.MustCompile("\u009b[0-?]*[ -/]*[@-~]")
	ctrlR = regexp.MustCompile("[\x1b\b\r\a\u0080-\u009f]")
)

func vulnSanitize(s string) string {
	for _, re := range []*regexp.Regexp{osc7, osc8, csi7, csi8, ctrlR} {
		s = re.ReplaceAllString(s, "")
	}
	return s
}

func colorizeSeverity(sev, display string) string {
	switch sev {
	case "critical":
		return ui.Paint(ui.ColorOut, "1;31", display)
	case "high":
		return ui.Paint(ui.ColorOut, "31", display)
	case "medium":
		return ui.Paint(ui.ColorOut, "33", display)
	case "low":
		return ui.Paint(ui.ColorOut, "32", display)
	}
	return display
}

func maxLevel(vs []*osvVuln) int {
	m := 0
	for _, v := range vs {
		m = max(m, v.level())
	}
	return m
}

func vulnsText(r vulnResults, maxSummary int, listSkipped bool) {
	fmt.Printf("Checking %s for vulnerabilities...\n", ui.Plural(r.checked, "package"))
	if len(r.skipped) > 0 {
		msg := fmt.Sprintf("(%s skipped - no supported source URL)", ui.Plural(len(r.skipped), "package"))
		if listSkipped {
			fmt.Println(msg + ":")
			sk := append([]string{}, r.skipped...)
			sort.Strings(sk)
			for _, f := range sk {
				fmt.Println("  " + vulnSanitize(f))
			}
		} else {
			fmt.Println(msg)
		}
	}
	fmt.Println()
	var open, patched []vulnFinding
	for _, f := range r.findings {
		if len(f.open) > 0 {
			open = append(open, f)
		}
		if len(f.patched) > 0 {
			patched = append(patched, f)
		}
	}
	if len(open) == 0 {
		if len(patched) == 0 {
			fmt.Println("No vulnerabilities found.")
		} else {
			fmt.Println("No open vulnerabilities found.")
		}
		patchedSummary(patched)
		return
	}
	sort.SliceStable(open, func(i, j int) bool { return maxLevel(open[i].open) > maxLevel(open[j].open) })
	total := 0
	for _, f := range open {
		fmt.Printf("%s (%s)\n", vulnSanitize(f.name), vulnSanitize(f.version))
		vs := append([]*osvVuln{}, f.open...)
		sort.SliceStable(vs, func(i, j int) bool { return vs[i].level() > vs[j].level() })
		for _, v := range vs {
			total++
			line := fmt.Sprintf("  %s (%s)", vulnSanitize(v.ID), colorizeSeverity(v.severity, v.severityDisplay()))
			if v.Summary != nil {
				t := vulnSanitize(*v.Summary)
				if maxSummary > 0 && len([]rune(t)) > maxSummary {
					t = string([]rune(t)[:maxSummary]) + "..."
				}
				line += " - " + t
			}
			fmt.Println(line)
			if fv := v.fixedVersions(); len(fv) > 0 {
				for i := range fv {
					fv[i] = vulnSanitize(fv[i])
				}
				fmt.Println("    Fixed in: " + strings.Join(fv, ", "))
			}
		}
		fmt.Println()
	}
	word := "vulnerabilities"
	if total == 1 {
		word = "vulnerability"
	}
	fmt.Printf("Found %d %s in %s\n", total, word, ui.Plural(len(open), "package"))
	patchedSummary(patched)
}

func patchedSummary(patched []vulnFinding) {
	if len(patched) == 0 {
		return
	}
	total := 0
	for _, f := range patched {
		total += len(f.patched)
	}
	fmt.Println()
	fmt.Printf("%d resolved by formula patches (not counted; pass --no-ignore-patches to include):\n", total)
	sort.SliceStable(patched, func(i, j int) bool { return patched[i].name < patched[j].name })
	for _, f := range patched {
		var ids []string
		for _, v := range f.patched {
			ids = append(ids, vulnSanitize(v.ID))
		}
		fmt.Printf("  %s: %s\n", vulnSanitize(f.name), strings.Join(ids, ", "))
	}
}

func vulnJSON(v *osvVuln) om {
	var summary any
	if v.Summary != nil {
		summary = *v.Summary
	}
	aliases := v.Aliases
	if aliases == nil {
		aliases = []string{}
	}
	fv := v.fixedVersions()
	if fv == nil {
		fv = []string{}
	}
	return om{{"id", v.ID}, {"severity", v.severityDisplay()}, {"summary", summary}, {"aliases", aliases}, {"fixed_versions", fv}}
}

func vulnsJSONOut(r vulnResults, unscanned om) {
	findings := []any{}
	for _, f := range r.findings {
		open, patched := []any{}, []any{}
		for _, v := range f.open {
			open = append(open, vulnJSON(v))
		}
		for _, v := range f.patched {
			patched = append(patched, vulnJSON(v))
		}
		findings = append(findings, om{{"formula", f.name}, {"version", f.version}, {"tag", f.tag},
			{"repo_url", f.repoURL}, {"vulnerabilities", open}, {"patched", patched}})
	}
	nz := func(s []string) []string {
		if s == nil {
			return []string{}
		}
		return s
	}
	if unscanned == nil {
		unscanned = om{}
	}
	data := om{{"findings", findings}, {"skipped_formulae", nz(r.skipped)}, {"checked", r.checked},
		{"complete", len(r.skipped) == 0 && len(r.outdatedWithoutSBM) == 0 && len(unscanned) == 0},
		{"outdated_without_sbom", nz(r.outdatedWithoutSBM)}, {"unscanned_formulae", unscanned}}
	b, _ := json.MarshalIndent(data, "", "  ")
	fmt.Println(string(b))
}

// --- the command --------------------------------------------------------------------

func cmdVulns(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	ftRaw, hasFT := o.Val("fix-type")
	n := 0
	for _, b := range []bool{o.Has("fix-available"), o.Has("no-fix-available"), hasFT} {
		if b {
			n++
		}
	}
	if n > 1 {
		ui.Odie("Options --fix-available, --no-fix-available and --fix-type are mutually exclusive.")
	}
	maxSummary := 60
	if raw, ok := o.Val("max-summary"); ok {
		if !regexp.MustCompile(`\A\d+\z`).MatchString(raw) {
			ui.Odie("Invalid usage: `--max-summary` must be a non-negative integer")
		}
		maxSummary, _ = strconv.Atoi(raw)
	}
	minLevel := 0
	if sev, ok := o.Val("severity"); ok {
		sev = strings.ToLower(sev)
		if _, ok := severityLevel[sev]; !ok {
			ui.Odie("Invalid usage: `--severity` must be one of: low, medium, high, critical")
		}
		minLevel = severityLevel[sev]
	}
	fixType := ""
	switch {
	case o.Has("fix-available"):
		fixType = "released"
	case o.Has("no-fix-available"):
		fixType = "unreleased"
	case hasFT:
		fixType = strings.ToLower(ftRaw)
		if !contains([]string{"released", "patch", "any", "none", "unreleased"}, fixType) {
			ui.Odie("Invalid usage: `--fix-type` must be one of: released, patch, any, none, unreleased")
		}
	}
	homebrew.EnsureAPI()

	var list []*homebrew.Formula
	unscanned := om{}
	var untrusted []string
	bf, hasBF := o.Val("brewfile")
	if hasBF || o.Has("brewfile") {
		bo := o
		if bf != "" {
			bo = o.withFlag("file", bf)
		}
		entries, _ := readBrewfile(bo)
		for _, e := range entries {
			if e.Kind != "brew" {
				continue
			}
			f := homebrew.LookupFormula(e.Name)
			if f == nil {
				ui.Odie("No available formula with the name \"%s\".", e.Name)
			}
			list = append(list, f)
		}
	}
	for _, name := range o.Pos {
		ref := resolvePackage(name, o.withFlag("formula", ""))
		if ref.f == nil {
			ui.Odie("No available formula with the name \"%s\".", name)
		}
		list = append(list, ref.f)
	}
	if !hasBF && !o.Has("brewfile") && len(o.Pos) == 0 {
		seen := map[string]bool{}
		for _, rack := range homebrew.InstalledFormulae() {
			tap := homebrew.InstalledTapOf(rack)
			if tap != "" && tap != "homebrew/core" {
				if err := homebrew.RequireTrusted("formula", tap, rack, "vulns", os.Args[1:]); err != nil {
					untrusted = append(untrusted, strings.SplitN(err.Error(), "\n", 2)[0])
					unscanned = append(unscanned, kv{rack, "untrusted_tap"})
					continue
				}
			}
			var f *homebrew.Formula
			if tap != "" && tap != "homebrew/core" {
				f = homebrew.LookupTapFormula(tap + "/" + rack)
			} else {
				f = homebrew.LookupFormula(rack)
			}
			if f == nil {
				unscanned = append(unscanned, kv{rack, "resolution_error"})
				continue
			}
			if !seen[f.Name] {
				seen[f.Name] = true
				list = append(list, f)
			}
		}
	}
	if o.Has("deps") {
		var extra []*homebrew.Formula
		for _, f := range list {
			for _, d := range recursiveDeps(f, depFilter{build: true}) {
				if g := homebrew.LookupFormula(d); g != nil {
					extra = append(extra, g)
				}
			}
		}
		list = append(list, extra...)
	}
	var uniq []*homebrew.Formula
	seen := map[string]bool{}
	for _, f := range list {
		if n := homebrew.QualifiedFormulaName(f); !seen[n] {
			seen[n] = true
			uniq = append(uniq, f)
		}
	}

	s := &vulnScanner{formulae: uniq, ignorePatches: !o.Has("no-ignore-patches"), minLevel: minLevel, fixType: fixType,
		targets: map[string]*vulnTarget{}, pi: &patchInclusion{commits: map[string]string{}, comparisons: map[string]bool{}}}
	res := s.scan()
	if o.Has("json") {
		vulnsJSONOut(res, unscanned)
	} else {
		vulnsText(res, maxSummary, o.Has("list-skipped"))
	}
	if len(untrusted) > 0 {
		ui.Opoo("%s from an untrusted tap not scanned:\n  %s\nRun `brew trust` on the formula or tap to include it in future scans.",
			ui.Plural(len(untrusted), "installed keg"), strings.Join(untrusted, "\n  "))
		ui.SetFailed()
	}
	if len(res.outdatedWithoutSBM) > 0 {
		names := append([]string{}, res.outdatedWithoutSBM...)
		sort.Strings(names)
		ui.Opoo("The installed source of %s could not be determined\n(older than the current formula and no SBOM was written at install time). Results above reflect\nthe current formula version, not what is installed. Run `brew upgrade` for accurate results.", strings.Join(names, ", "))
		ui.SetFailed()
	}
	for _, e := range unscanned {
		if e.v == "resolution_error" {
			ui.Onoe("Some installed formulae could not be resolved.\nReconcile scan coverage with `brew info --installed`.")
			ui.SetFailed()
			break
		}
	}
	if res.anyOpen() {
		ui.SetFailed()
	}
	ui.ExitIfFailed()
}
