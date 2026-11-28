package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// `brew bump-formula-pr` (dev-cmd/bump-formula-pr.rb).

type preparedBump struct {
	path, oldContents, message, prMessage, name, newVersion string
	additional                                              []string
}

// bumpURLAutomaticMirror is URL.automatic_mirror.
func bumpURLAutomaticMirror(u string) string {
	parts := strings.SplitN(u, "://", 2)
	if len(parts) != 2 || !contains([]string{"http", "https", "ftp"}, strings.ToLower(parts[0])) {
		return ""
	}
	for _, m := range [][2]string{{"ftp.gnu.org/gnu/", "ftpmirror.gnu.org/"},
		{"download.savannah.gnu.org/", "download-mirror.savannah.gnu.org/"},
		{"www.apache.org/dyn/closer.lua?path=", "archive.apache.org/dist/"},
		{"mirrors.ocf.berkeley.edu/debian/", "mirrorservice.org/sites/ftp.debian.org/debian/"}} {
		if strings.HasPrefix(parts[1], m[0]) {
			return parts[0] + "://" + m[1] + strings.TrimPrefix(parts[1], m[0])
		}
	}
	return ""
}

// bumpUpdateURL is update_url.
func bumpUpdateURL(old, oldV, newV string) string {
	n := strings.ReplaceAll(old, oldV, newV)
	if strings.Contains(oldV, ".") {
		n = strings.ReplaceAll(n, strings.ReplaceAll(oldV, ".", "_"), strings.ReplaceAll(newV, ".", "_"))
	}
	op, np := strings.Split(oldV, "."), strings.Split(newV, ".")
	if len(op) < 2 || len(np) != len(op) {
		return n
	}
	po, pn := strings.Join(op[:len(op)-1], "."), strings.Join(np[:len(np)-1], ".")
	if po == "" || pn == "" {
		return n
	}
	return regexp.MustCompile(`/(v?)`+regexp.QuoteMeta(po)+`/`).ReplaceAllString(n, "/${1}"+pn+"/")
}

// pypiURLForVersion is PyPI.update_pypi_url.
func pypiURLForVersion(old, newV string) string {
	p := newPyPackage(old, true, "")
	if !p.isPyPI {
		return ""
	}
	b, err := homebrew.HttpGet("https://pypi.org/pypi/"+p.Name()+"/"+newV+"/json", "")
	if err != nil {
		return ""
	}
	var j struct {
		URLs []struct {
			PackageType string `json:"packagetype"`
			Filename    string `json:"filename"`
			URL         string `json:"url"`
		} `json:"urls"`
	}
	if json.Unmarshal(b, &j) != nil {
		return ""
	}
	for _, u := range j.URLs {
		if u.PackageType == "sdist" {
			return u.URL
		}
	}
	for _, u := range j.URLs {
		if regexp.MustCompile(`[.-]py3[^-]*-none-any.whl$`).MatchString(u.Filename) {
			return u.URL
		}
	}
	return ""
}

// bumpFetch is fetch_resource_and_forced_version: it downloads url (or, with
// a tag, resolves the tag's commit) and reports whether the version had to
// be forced. For a tag it returns the revision instead of a path.
func bumpFetch(name, newVersion, u, tag string) (string, bool) {
	detected := version.Detect(u, tag)
	forced := newVersion != "" && newVersion != detected
	v := detected
	if forced {
		v = newVersion
	}
	if v == "" {
		ui.Odie("Couldn't identify version, specify it using `--version=`.")
	}
	if tag != "" || downloadStrategy(u, "") == "git" {
		ui.Ohai("Cloning %s", u)
		out, err := exec.Command("git", "ls-remote", "--end-of-options", u, "refs/tags/"+tag, "refs/tags/"+tag+"^{}").Output()
		if err != nil {
			ui.Odie("Failure while executing; `git ls-remote %s` exited with %d.", u, exitCode(err))
		}
		rev := ""
		for _, l := range strings.Split(string(out), "\n") {
			f := strings.Fields(l)
			if len(f) == 2 && (rev == "" || strings.HasSuffix(f[1], "^{}")) {
				rev = f[0]
			}
		}
		return rev, forced
	}
	sum := sha256.Sum256([]byte(u))
	base := filepath.Base(strings.SplitN(u, "?", 2)[0])
	dst := filepath.Join(paths.MiseBrewCacheDir(), "downloads", hex.EncodeToString(sum[:])+"--"+name+"-"+v+version.Extname(base))
	ui.Ohai("Downloading %s", u)
	if err := download(u, dst, "", false); err != nil {
		ui.Odie("%v", err)
	}
	return dst, forced
}

// validateTar is Utils::Tar.validate_file.
func validateTar(p string) {
	if !regexp.MustCompile(`\.(?:tar(?:\.(?:gz|bz2|xz|zst|lz|lzma))?|t[gbx]z)$`).MatchString(p) {
		return
	}
	if exec.Command("tar", "--list", "--file", p).Run() != nil {
		ui.Odie("%s is not a valid tar file!", p)
	}
}

// githubReleaseNotes is github_release_notes.
func githubReleaseNotes(newURL string, added map[string]bool) string {
	m := regexp.MustCompile(`^https://github\.com/([\w-]+)/([\w-]+)/archive/refs/tags/(v?[.0-9]+)\.tar\.`).FindStringSubmatch(newURL)
	if m == nil {
		return ""
	}
	id := m[1] + "/" + m[2] + "/" + m[3]
	data, err := ghOpenRESTMap(fmt.Sprintf("%s/repos/%s/%s/releases/tags/%s", ghAPIURL, m[1], m[2], m[3]), nil)
	if err != nil || added[id] {
		return ""
	}
	body, _ := data["body"].(string)
	if strings.TrimSpace(body) == "" {
		return ""
	}
	pre := ""
	if data["prerelease"] == true {
		pre = "pre"
	}
	if r := []rune(body); len(r) > 32768 {
		body = string(r[:32765]) + "..."
	}
	h := html.EscapeString(fmt.Sprint(data["html_url"]))
	added[id] = true
	return fmt.Sprintf("<details>\n  <summary>%srelease notes</summary>\n  <pre>%s</pre>\n  <p>View the full release notes at <a href=\"%s\">%s</a>.</p>\n</details>\n", pre, body, h, h)
}

// patchRemovalReason is GitHub::PatchInclusion#removal_reason.
func (p *patchInclusion) removalReason(patchURL, sourceURL, tag, revision string) string {
	if !p.available() {
		return ""
	}
	pm := regexp.MustCompile(`\Ahttps://github\.com/([\w.-]+/[\w.-]+)/commit/([a-fA-F0-9]{40})\.(?:patch|diff)(?:\?full_index=1)?\z`).FindStringSubmatch(patchURL)
	if pm == nil {
		return ""
	}
	sm := regexp.MustCompile(`\Ahttps://github\.com/([\w.-]+/[\w.-]+?)(?:\.git)?(?:/(.*))?\z`).FindStringSubmatch(sourceURL)
	if sm == nil || !strings.EqualFold(sm[1], pm[1]) {
		return ""
	}
	repo, sha, path := pm[1], strings.ToLower(pm[2]), sm[2]
	var ref, label string
	if path == "" {
		if revision == "" && tag == "" {
			return ""
		}
		if revision != "" && !regexp.MustCompile(`\A[a-fA-F0-9]{40}\z`).MatchString(revision) {
			return ""
		}
		ref, label = revision, tag
		if ref == "" {
			ref = "refs/tags/" + tag
		}
		if label == "" {
			label = revision
		}
	} else {
		rt := ""
		if m := regexp.MustCompile(`\Aarchive/(?:refs/tags/)?(.+)\.(?:tar\.gz|tar\.bz2|tar\.xz|tgz|zip)\z`).FindStringSubmatch(path); m != nil {
			rt = m[1]
		} else if m := regexp.MustCompile(`\Areleases/download/([^/]+)/[^/]+\z`).FindStringSubmatch(path); m != nil {
			rt = m[1]
		}
		if rt == "" || strings.HasPrefix(rt, "refs/") {
			return ""
		}
		label, _ = url.PathUnescape(rt)
		ref = "refs/tags/" + label
	}
	release, err := p.includedInRef(repo, sha, ref)
	if err != nil {
		ui.Opoo("Retaining patch because GitHub inclusion could not be checked:\n%s\n%v", patchURL, err)
		return ""
	}
	if release == "" {
		return ""
	}
	return fmt.Sprintf("Removed patch [`%s`](https://github.com/%s/commit/%s): the commit is included in `%s` (`%s`). [Compare commits](https://github.com/%s/compare/%s...%s).",
		sha, repo, sha, strings.ReplaceAll(label, "`", ""), release, repo, sha, release)
}

var patchPlatformBlocks = func() []string {
	out := []string{"on_intel", "on_arm", "on_macos", "on_linux", "on_system"}
	for _, v := range macOSSymbols {
		out = append(out, "on_"+v)
	}
	return out
}()

// patchSourceAmbiguous is patch_source_ambiguous?: a `url` inside a platform
// block of the formula's stable scope.
func (e *rbEditor) patchSourceAmbiguous() bool {
	var walk func([]*rbStanza, bool) bool
	walk = func(l []*rbStanza, inPlatform bool) bool {
		for _, s := range l {
			if s.name == "url" && inPlatform {
				return true
			}
			if s.block && (s.name == "stable" || contains(patchPlatformBlocks, s.name)) {
				if walk(s.body, inPlatform || contains(patchPlatformBlocks, s.name)) {
					return true
				}
			}
		}
		return false
	}
	return walk(e.children, false)
}

// removeIncludedPatches is FormulaAST#remove_patches with patches_for_removal
// for whole `patch do … end` blocks in the formula body: each is removed
// (with its leading comments) when every URL it applies is in the release.
func (e *rbEditor) removeIncludedPatches(fn func([]string) bool) {
	for _, st := range e.children {
		if st.name != "patch" || !st.block {
			continue
		}
		head := strings.TrimSpace(e.src[st.start+len("patch") : st.headEnd])
		if head != "" && !regexp.MustCompile(`^\(?:p\d+\)?$`).MatchString(head) {
			continue
		}
		var urls []string
		ok := true
		for _, c := range st.body {
			if !contains([]string{"url", "sha256", "directory", "type", "resolves"}, c.name) {
				ok = false
				break
			}
			if c.name == "url" {
				v, _, _, lit := e.firstArgument(c)
				if !lit || strings.Contains(e.src[c.start:c.end], ",") {
					ok = false
					break
				}
				if !contains(urls, v) {
					urls = append(urls, v)
				}
			}
		}
		if ok && len(urls) > 0 && fn(urls) {
			e.removeStanzaNode(st, true)
		}
	}
}

// bumpFormulaVersion is formula_version: the stable version of contents.
func bumpFormulaVersion(f *homebrew.Formula, path, contents string) string {
	o := formulaOptions(f, path)
	o.Platform = targetPlatform()
	js, err := describeRaw([]byte(contents), o)
	if err != nil {
		ui.Odie("%v", err)
	}
	var d formulaDescription
	_ = json.Unmarshal([]byte(js), &d)
	if d.Stable == nil {
		return ""
	}
	return d.Stable.Version
}

type bumpFormulaArgs struct {
	o                                 Opts
	dryRun, writeOnly, commit, noFork bool
	url, sha256, tag, revision, ver   string
	mirrors                           []string
	forkOrg, message, writePRTo       string
}

func (b *bumpFormulaArgs) checkThrottle(f *homebrew.Formula, d *formulaDescription, newV string) {
	if d.ThrottleRate == nil && d.ThrottleDays == nil {
		return
	}
	allows := false
	if d.ThrottleRate != nil {
		t := version.Tokens(newV)
		patch := 0
		if len(t) > 2 {
			fmt.Sscan(t[2], &patch)
		}
		allows = patch%*d.ThrottleRate == 0
	}
	if !allows && d.ThrottleDays != nil {
		last := formulaLastUpdated(lcFormula(f), d.Path)
		allows = last == 0 || (nowUnix()-last) >= int64(*d.ThrottleDays)*86400
	}
	if allows {
		return
	}
	var items []string
	if d.ThrottleRate != nil {
		items = append(items, fmt.Sprintf("%d releases on multiples of %d", *d.ThrottleRate, *d.ThrottleRate))
	}
	if d.ThrottleDays != nil {
		items = append(items, fmt.Sprintf("%d %s", *d.ThrottleDays, map[bool]string{true: "day", false: "days"}[*d.ThrottleDays == 1]))
	}
	ui.Odie("%s should only be updated every %s", f.Name, strings.Join(items, " or "))
}

func (b *bumpFormulaArgs) checkNewVersion(f *homebrew.Formula, d *formulaDescription, repo, rel, ver, u, tag string) {
	if ver == "" {
		if u == "" {
			return
		}
		if ver = version.Detect(u, tag); ver == "" {
			return
		}
	}
	b.checkThrottle(f, d, ver)
	if !b.writeOnly {
		ghCheckDuplicatePullRequests(f.Name, repo, rel, "", ver, ui.Quiet, homebrew.OfficialTap(f.Tap), false)
	}
}

func cmdBumpFormulaPR(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	b := &bumpFormulaArgs{o: o, dryRun: o.Has("dry-run"), writeOnly: o.Has("write-only"), commit: o.Has("commit"),
		noFork: o.Has("no-fork")}
	b.url, _ = o.Val("url")
	b.sha256, _ = o.Val("sha256")
	b.tag, _ = o.Val("tag")
	b.revision, _ = o.Val("revision")
	b.ver, _ = o.Val("version")
	b.forkOrg, _ = o.Val("fork-org")
	b.message, _ = o.Val("message")
	b.writePRTo, _ = o.Val("write-pr-to")
	if m, ok := o.Val("mirror"); ok && m != "" {
		b.mirrors = strings.Split(m, ",")
	}
	conflict := func(a, c string) {
		if o.Has(a) && o.Has(c) {
			ui.Odie("Options --%s and --%s are mutually exclusive.", a, c)
		}
	}
	for _, p := range [][2]string{{"dry-run", "write-pr-to"}, {"write-only", "write-pr-to"}, {"dry-run", "write-only"},
		{"no-audit", "strict"}, {"no-audit", "online"}, {"url", "tag"}} {
		conflict(p[0], p[1])
	}
	if o.Has("commit") && !o.Has("write-only") {
		ui.Odie("Option --commit requires --write-only.")
	}
	if o.Has("sha256") && !o.Has("url") {
		ui.Odie("Option --sha256 requires --url.")
	}
	if len(o.Pos) > 1 {
		ui.Odie("Invalid usage: This command accepts at most 1 formula argument.")
	}
	if b.revision != "" && b.tag == "" && b.ver == "" {
		ui.Odie("Invalid usage: `--revision` must be passed with either `--tag` or `--version`!")
	}
	if len(o.Pos) == 0 {
		ui.Odie("No formula found!")
	}
	homebrew.EnsureAPI()
	var f *homebrew.Formula
	retried := false
	for {
		ref := resolvePackage(o.Pos[0], o.withFlag("formula", ""))
		f = ref.f
		msg := ""
		tap := ""
		if f != nil {
			tap = f.Tap
			if tap == "" {
				tap = "homebrew/core"
			}
		}
		switch {
		case f == nil:
			ui.Odie("No available formula with the name \"%s\".", o.Pos[0])
		case f.Disabled && !hasEnabledVariation(f):
			msg = "This formula is disabled!"
		case fmt.Sprint(homebrew.FormulaRawMap(f)["deprecation_reason"]) == "does_not_build":
			msg = "This formula is deprecated and does not build!"
		case !homebrew.IsLocalTap(tap):
			msg = "This formula is not in a tap!"
		case !paths.IsDir(filepath.Join(homebrew.LocalTapPath(tap), ".git")):
			msg = "This formula's tap is not a Git repository!"
		}
		if msg == "" {
			break
		}
		if retried {
			ui.Odie("%s", msg)
		}
		// CoreTap.instance.install(force: true)
		retried = true
		runSelf("tap", "--force", "homebrew/core")
		homebrew.FormulaCache = map[string]*homebrew.Formula{}
	}
	tap := f.Tap
	if tap == "" {
		tap = "homebrew/core"
	}
	if !tapAllowBump(tap, f.Name) {
		ui.Odie("Whoops, the %s formula has its version update\npull requests automatically opened by BrewTestBot every ~3 hours!\nWe'd still love your contributions, though, so try another one\nthat is excluded from autobump list (i.e. it has 'no_autobump!'\nmethod or 'livecheck' block with 'skip'.)\n", f.Name)
	}
	if !b.writeOnly && ghTooManyOpenPRs(tap) {
		ui.Odie("You have too many PRs open: close or merge some first!")
	}
	dir := homebrew.LocalTapPath(tap)
	path := filepath.Join(dir, filepath.FromSlash(f.RubySourcePath))
	d := describeFormulaFile(f, path)
	if d.Stable == nil {
		ui.Odie("%s: no stable specification found!", f.Name)
	}
	repo := tapRemoteRepository(dir)
	if repo == "" {
		ui.Odie("%s tap does not have a remote repository!", tap)
	}
	rel, _ := filepath.Rel(dir, path)
	if !b.writeOnly {
		ghCheckDuplicatePullRequests(f.Name, repo, rel, "open", "", ui.Quiet, homebrew.OfficialTap(tap), false)
	}
	all := []string{o.Pos[0]}
	if s, ok := o.Val("bump-synced"); ok && s != "" {
		all = strings.Split(s, ",")
	}
	added := map[string]bool{}
	pi := &patchInclusion{commits: map[string]string{}, comparisons: map[string]bool{}}
	var undo []func()
	restoreOnFailure := !b.dryRun && !b.writeOnly
	restore := func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
	defer func() {
		if r := recover(); r != nil {
			if b.writePRTo != "" || restoreOnFailure {
				restore()
			}
			panic(r)
		}
	}()
	var commits []preparedBump
	for _, name := range all {
		cf := f
		if name != o.Pos[0] {
			if cf = homebrew.LookupFormula(name); cf == nil {
				ui.Odie("No available formula with the name \"%s\".", name)
			}
		}
		commits = append(commits, b.prepare(cf, tap, dir, repo, added, pi, &undo))
	}
	for _, c := range commits {
		if b.runAudit(c, &undo, len(all) > 1) {
			ui.Odie("`brew audit` failed for %s!", c.name)
		}
	}
	restoreOnFailure = false
	newV := commits[0].newVersion
	title := f.Name + " " + newV
	if len(all) > 1 {
		max := 72 - len(newV) - 1
		s := strings.Join(all, " ")
		if len(s) > max {
			s = s[:max-3] + "..."
		}
		title = s + " " + newV
	}
	msg := bumpPRMessage("bump-formula-pr", b.message)
	for _, c := range commits {
		if c.prMessage == "" {
			continue
		}
		if len(commits) != 1 {
			msg += "<h4>" + c.name + "</h4>"
		}
		msg += c.prMessage + "<hr>"
	}
	if b.writePRTo != "" {
		formulae := map[string]string{}
		for _, c := range commits {
			content, _ := os.ReadFile(c.path)
			formulae[strings.TrimSuffix(filepath.Base(c.path), ".rb")] = string(content)
		}
		_ = os.MkdirAll(b.writePRTo, 0o755)
		data, _ := json.Marshal(om{{"base", strings.TrimSpace(gitOut(dir, "rev-parse", "HEAD"))}, {"version", newV},
			{"title", title}, {"body", msg}, {"formulae", formulae}})
		if err := os.WriteFile(filepath.Join(b.writePRTo, f.Name+".json"), data, 0o644); err != nil {
			ui.Odie("%v", err)
		}
		restore()
		return
	}
	if b.writeOnly && !b.commit {
		return
	}
	var bc []bumpCommit
	for _, c := range commits {
		bc = append(bc, bumpCommit{c.path, c.oldContents, c.message, c.additional})
	}
	u := bumpCreatePR(bumpInfo{tap, "bump-" + f.Name + "-" + newV, title, msg, bc}, b.dryRun, b.noFork || b.writeOnly, b.forkOrg, b.commit)
	if u == "" {
		return
	}
	if o.Has("no-browse") {
		fmt.Println(u)
	} else {
		browserOpen(u)
	}
}

func hasEnabledVariation(f *homebrew.Formula) bool {
	m := homebrew.FormulaRawMap(f)
	v, _ := m["variations"].(map[string]any)
	for _, x := range v {
		if xm, _ := x.(map[string]any); xm != nil {
			if d, ok := xm["disabled"]; ok && d != true {
				return true
			}
		}
	}
	return false
}

func (b *bumpFormulaArgs) prepare(f *homebrew.Formula, tap, dir, repo string, added map[string]bool, pi *patchInclusion, undo *[]func()) preparedBump {
	path := filepath.Join(dir, filepath.FromSlash(f.RubySourcePath))
	d := describeFormulaFile(f, path)
	st := d.Stable
	if st == nil {
		ui.Odie("%s: no stable specification found!", f.Name)
	}
	rel, _ := filepath.Rel(dir, path)
	prMsg := ""
	newURL, newV := b.url, b.ver
	if newV != "" {
		b.checkNewVersion(f, d, repo, rel, newV, "", "")
	}
	for _, r := range st.Resources {
		if !strings.HasPrefix(r.Name, "homebrew-") {
			ui.Opoo("This formula has resources that may need to be updated.")
			break
		}
	}
	oldMirrors := st.Mirrors
	newMirrors := b.mirrors
	if newURL != "" {
		if m := bumpURLAutomaticMirror(newURL); m != "" {
			if newMirrors == nil {
				newMirrors = []string{m}
			}
			if len(newMirrors) == 0 && len(oldMirrors) > 0 {
				if b.o.Has("force") {
					ui.Opoo("%s: Removing all mirrors because a `--mirror=` argument was not specified.", f.Name)
				} else {
					ui.Odie("%s: a `--mirror=` argument for updating the mirror URL(s) was not specified.\nUse `--force` to remove all mirrors.\n", f.Name)
				}
			}
		}
	}
	newHash, newTag, newRev := b.sha256, b.tag, b.revision
	oldURL := st.URL
	if oldURL == "" {
		ui.Odie("%s: no stable URL found!", f.Name)
	}
	oldTag := st.Specs["tag"]
	oldV := st.Version
	forced := newV != ""
	urlHash := false
	switch {
	case newURL != "" && newHash != "":
		if newV == "" {
			b.checkNewVersion(f, d, repo, rel, "", newURL, "")
		}
		urlHash = true
	case newTag != "" && newRev != "":
		if newV == "" {
			b.checkNewVersion(f, d, repo, rel, "", oldURL, newTag)
		}
	case st.Checksum == "":
		if newTag == "" && newV == "" && newRev == "" {
			ui.Odie("Invalid usage: %s: no `--tag` or `--version` argument specified!", f.Name)
		}
		if oldTag != "" {
			if newTag == "" {
				newTag = strings.ReplaceAll(oldTag, oldV, newV)
			}
			if newTag == oldTag {
				ui.Odie("You need to bump this formula manually since the new tag\nand old tag are both %s.\n", newTag)
			}
			if newV == "" {
				b.checkNewVersion(f, d, repo, rel, "", oldURL, newTag)
			}
			newRev, forced = bumpFetch(f.Name, newV, oldURL, newTag)
		} else if newRev == "" {
			ui.Odie("%s: the current URL requires specifying a `--revision=` argument.", f.Name)
		}
	case newURL == "" && newV == "":
		ui.Odie("Invalid usage: %s: no `--url` or `--version` argument specified!", f.Name)
	default:
		if newURL == "" && newV != "" {
			newURL = pypiURLForVersion(oldURL, newV)
		}
		if newURL == "" && newV != "" {
			newURL = bumpUpdateURL(oldURL, oldV, newV)
			if len(newMirrors) == 0 && len(oldMirrors) > 0 {
				newMirrors = nil
				for _, m := range oldMirrors {
					newMirrors = append(newMirrors, bumpUpdateURL(m, oldV, newV))
				}
			}
		}
		if newURL == oldURL {
			ui.Odie("You need to bump this formula manually since the new URL\nand old URL are both:\n  %s\n", newURL)
		}
		if newURL == "" {
			ui.Odie("There was an issue generating the updated url, you may need to create the PR manually")
		}
		if newV == "" {
			b.checkNewVersion(f, d, repo, rel, "", newURL, "")
		}
		var p string
		p, forced = bumpFetch(f.Name, newV, newURL, "")
		validateTar(p)
		newHash = fileSHA(p)
		urlHash = true
	}

	oldBytes, _ := os.ReadFile(path)
	oldContents := string(oldBytes)
	e := newRbEditor(oldContents)
	if d.Rev != 0 {
		if err := e.removeStanza("revision"); err != nil {
			ui.Odie("%v", err)
		}
	}
	if len(st.Mirrors) > 0 {
		if err := e.removeStableStanzas("mirror"); err != nil {
			ui.Odie("%v", err)
		}
	}
	must := func(err error) {
		if err != nil {
			ui.Odie("%v", err)
		}
	}
	if urlHash {
		if newURL == "" {
			ui.Odie("%s: no new URL found!", f.Name)
		}
		must(e.replaceStableStanzaValue("url", newURL))
		must(e.replaceStableStanzaValue("sha256", newHash))
	} else {
		if newRev == "" {
			ui.Odie("%s: no new revision found!", f.Name)
		}
		if newTag != "" {
			must(e.replaceStableStanzaHashValue("url", "tag", newTag))
		} else if newURL != "" {
			must(e.replaceStableStanzaValue("url", newURL))
		}
		must(e.replaceStableStanzaHashValue("url", "revision", newRev))
	}
	var add []string
	if newURL != "" {
		for _, m := range newMirrors {
			add = append(add, "mirror "+rubyInspect(m))
		}
	}
	if forced && newV != "" && newV != "0" {
		if e.stableStanzaExists("version") {
			must(e.replaceStableStanzaValue("version", newV))
		} else {
			add = append(add, "version "+rubyInspect(newV))
		}
	} else if forced && newV == "0" && e.stableStanzaExists("version") {
		must(e.removeStableStanza("version"))
	}
	if len(add) > 0 {
		must(e.addStableStanzasAfter("url", add))
	}
	newContents := e.process()
	newFV := bumpFormulaVersion(f, path, newContents)
	switch c := version.Compare(newFV, oldV); {
	case c < 0:
		ui.Odie("You need to bump this formula manually since changing the version\nfrom %s to %s would be a downgrade.\n", oldV, newFV)
	case c == 0:
		ui.Odie("You need to bump this formula manually since the new version\nand old version are both %s.\n", newFV)
	}
	e2 := newRbEditor(newContents)
	if !e2.patchSourceAmbiguous() {
		src := newURL
		if src == "" {
			src = oldURL
		}
		e2.removeIncludedPatches(func(urls []string) bool {
			reasons := map[string]string{}
			for _, u := range urls {
				r := pi.removalReason(u, src, newTag, newRev)
				if r == "" {
					return false
				}
				reasons[u] = r
			}
			for _, u := range urls {
				if b.dryRun {
					ui.Ohai("Would remove patch: %s", u)
				} else {
					ui.Ohai("Removing patch: %s", u)
				}
				fmt.Println(reasons[u])
				prMsg += "\n\n" + reasons[u]
			}
			return true
		})
		newContents = e2.process()
	}
	if !b.dryRun {
		*undo = append(*undo, func() { _ = writeKeepingMode(path, oldBytes) })
		if err := writeKeepingMode(path, []byte(newContents)); err != nil {
			ui.Odie("%v", err)
		}
	}
	var boxes []string
	if newRbEditor(newContents).containsCall("patch") {
		ui.Opoo("This formula has patches that may be resolved upstream.")
		boxes = append(boxes, "- [ ] `patch` blocks have been checked.")
	}
	pair := aliasUpdatePair(f.Aliases, newFV)
	if pair != nil {
		ui.Ohai("Renaming alias %s to %s", pair[0], pair[1])
	}
	boxes = append(boxes, b.resourceCheckboxes(f, path, newContents, newFV)...)
	if len(boxes) > 0 {
		prMsg += "\n\n" + strings.Join(boxes, "\n") + "\n"
	}
	var additional []string
	for _, a := range pair {
		additional = append(additional, filepath.Join(dir, "Aliases", a))
	}
	return preparedBump{path: path, oldContents: oldContents, message: f.Name + " " + newFV,
		prMessage: prMsg + githubReleaseNotes(newURL, added), name: homebrew.QualifiedFormulaName(f),
		newVersion: newFV, additional: additional}
}

func (b *bumpFormulaArgs) resourceCheckboxes(f *homebrew.Formula, path, contents, newV string) []string {
	var boxes []string
	results := map[string]string{}
	checked := false
	if !b.dryRun {
		extra, _ := b.o.Val("python-extra-packages")
		exclude, _ := b.o.Val("python-exclude-packages")
		pkg, pkgSet := b.o.Val("python-package-name")
		po := pyOptions{version: newV, packageName: pkg, packageNameSet: pkgSet, installDeps: b.o.Has("install-dependencies"),
			quiet: ui.Quiet, ignoreNonPyPI: true}
		if extra != "" {
			po.extra = strings.Split(extra, ",")
		}
		if exclude != "" {
			po.exclude = strings.Split(exclude, ",")
		}
		checked = updatePythonResources(f, po)
		versions := b.resourceVersions()
		d := describeFormulaFile(f, path)
		if d.Stable != nil {
			for _, r := range d.Stable.Resources {
				if r.LCFormula == ":parent" && versions[r.Name] == nil {
					results[r.Name] = b.updateResourceBlock(f, path, r, newV)
				}
			}
			for _, r := range d.Stable.Resources {
				vd := versions[r.Name]
				if vd == nil {
					continue
				}
				cur, lat := vd[0], vd[1]
				switch {
				case cur == "" || lat == "":
					ui.Opoo("Could not determine versions for resource \"%s\"", r.Name)
					results[r.Name] = "version_unknown"
				case cur == lat:
					results[r.Name] = "up_to_date"
				default:
					down := version.Compare(cur, lat) > 0 && cur != r.Specs["revision"]
					res := b.updateResourceBlock(f, path, r, lat)
					if res == "success" && down {
						res = "downgraded"
					}
					results[r.Name] = res
				}
			}
		}
	}
	var failed, downgraded []string
	for _, n := range sortedKeys(results) {
		switch results[n] {
		case "success", "up_to_date":
		case "downgraded":
			downgraded = append(downgraded, n)
		default:
			failed = append(failed, n)
		}
	}
	d := describeFormulaFile(f, path)
	unchecked := false
	if d.Stable != nil {
		for _, r := range d.Stable.Resources {
			if !strings.HasPrefix(r.Name, "homebrew-") && results[r.Name] == "" && r.LCFormula != ":parent" {
				unchecked = true
			}
		}
	}
	if len(failed) > 0 || (!checked && unchecked) {
		boxes = append(boxes, "- [ ] `resource` blocks have been checked for updates.")
		if len(failed) > 0 {
			var lines []string
			for _, n := range failed {
				lines = append(lines, fmt.Sprintf("  - Resource `%s` failed to auto-update (%s).", n, results[n]))
			}
			boxes = append(boxes, strings.Join(lines, "\n")+"\n")
		}
	}
	if len(downgraded) > 0 {
		var names []string
		for _, n := range downgraded {
			names = append(names, "`"+n+"`")
		}
		verb := "were"
		if len(downgraded) == 1 {
			verb = "was"
		}
		boxes = append(boxes, fmt.Sprintf("**Warning:** %s %s downgraded to match the latest upstream version.", strings.Join(names, ", "), verb))
	}
	if strings.Contains(contents, "TODO:") || strings.Contains(contents, "FIXME:") {
		boxes = append(boxes, "- [ ] TODO and FIXME comments have been checked.")
	}
	return boxes
}

func sortedKeys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sortStrings(out)
	return out
}

// resourceVersions is parse_resource_versions_arg.
func (b *bumpFormulaArgs) resourceVersions() map[string][]string {
	raw, _ := b.o.Val("resource-versions")
	out := map[string][]string{}
	if raw == "" {
		return out
	}
	var l []map[string]any
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		ui.Opoo("Failed to parse --resource-versions JSON: %v", err)
		return out
	}
	for _, r := range l {
		s := func(k string) string {
			if v, ok := r[k].(string); ok {
				return v
			}
			return ""
		}
		out[s("name")] = []string{s("current_version"), s("latest_version")}
	}
	return out
}

// updateResourceBlock is update_resource_block!.
func (b *bumpFormulaArgs) updateResourceBlock(f *homebrew.Formula, path string, r fdResource, newV string) string {
	oldV := r.Version
	ui.Ohai("Updating resource \"%s\" from %s to %s", r.Name, oldV, newV)
	src, _ := os.ReadFile(path)
	e := newRbEditor(string(src))
	if downloadStrategy(r.URL, r.Using) == "git" {
		oldTag, oldRev := r.Specs["tag"], r.Specs["revision"]
		var tag, newRev string
		switch {
		case oldTag != "":
			tag = bumpUpdateURL(oldTag, oldV, newV)
			if tag == oldTag {
				ui.Opoo("You need to bump resource \"%s\" manually since the new tag\nand old tag are both:\n  %s\n", r.Name, tag)
				return "tag_unchanged"
			}
		case oldRev == oldV:
			newRev = newV
		default:
			ui.Opoo("Could not resolve a revision for resource \"%s\" version %s.", r.Name, newV)
			return "revision_unresolved"
		}
		rev, forced := bumpFetch(r.Name, newV, r.URL, tag)
		if newRev == "" {
			newRev = rev
		}
		if newRev == "" {
			ui.Opoo("Could not resolve a revision for resource \"%s\" tag %s.", r.Name, tag)
			return "revision_unresolved"
		}
		if tag != "" {
			_ = e.replaceResourceStanzaHashValue(r.Name, "url", "tag", tag)
		}
		if oldRev != "" {
			_ = e.replaceResourceStanzaHashValue(r.Name, "url", "revision", newRev)
		}
		if forced {
			if e.resourceStanzaExists(r.Name, "version") {
				_ = e.replaceResourceStanzaValue(r.Name, "version", newV, nil)
			} else if res, err := e.resource(r.Name); err == nil {
				_ = e.addStanzasAfter("url", []string{"version " + rubyInspect(newV)}, res)
			}
		}
		_ = writeKeepingMode(path, []byte(e.process()))
		return "success"
	}
	newURL := bumpUpdateURL(r.URL, oldV, newV)
	if newURL == r.URL {
		ui.Opoo("You need to bump resource \"%s\" manually since the new URL\nand old URL are both:\n  %s\n", r.Name, newURL)
		return "url_unchanged"
	}
	p, forced := bumpFetch(r.Name, newV, newURL, "")
	validateTar(p)
	hash := fileSHA(p)
	old := r.URL
	if err := e.replaceResourceStanzaValue(r.Name, "url", newURL, &old); err != nil {
		ui.Opoo("Failed to update resource \"%s\": %v", r.Name, err)
		return "fetch_failed"
	}
	for _, m := range r.Mirrors {
		mm := m
		if nm := bumpUpdateURL(m, oldV, newV); nm != "" {
			_ = e.replaceResourceStanzaValue(r.Name, "mirror", nm, &mm)
		}
	}
	if r.Checksum != "" {
		oc := r.Checksum
		_ = e.replaceResourceStanzaValue(r.Name, "sha256", hash, &oc)
	}
	if forced {
		if e.resourceStanzaExists(r.Name, "version") {
			_ = e.replaceResourceStanzaValue(r.Name, "version", newV, nil)
		} else if res, err := e.resource(r.Name); err == nil {
			_ = e.addStanzasAfter("sha256", []string{"version " + rubyInspect(newV)}, res)
		}
	}
	_ = writeKeepingMode(path, []byte(e.process()))
	return "success"
}

// runAudit is run_audit: true when the audit failed.
func (b *bumpFormulaArgs) runAudit(c preparedBump, undo *[]func(), skipSynced bool) bool {
	a := []string{"--formula"}
	if b.o.Has("strict") {
		a = append(a, "--strict")
	}
	if b.o.Has("online") {
		a = append(a, "--online")
	}
	if skipSynced {
		a = append(a, "--except=synced_versions_formulae")
	}
	if b.dryRun {
		if b.o.Has("no-audit") {
			ui.Ohai("Skipping `brew audit`")
		} else {
			ui.Ohai("brew audit %s %s", strings.Join(a, " "), filepath.Base(c.path))
		}
		return false
	}
	if len(c.additional) == 2 {
		src, dst := c.additional[0], c.additional[1]
		if _, err := os.Lstat(dst); err == nil {
			ui.Odie("Alias %s already exists.", filepath.Base(dst))
		}
		if err := os.Rename(src, dst); err == nil {
			*undo = append(*undo, func() { _ = os.Rename(dst, src) })
		}
	}
	if b.o.Has("no-audit") {
		ui.Ohai("Skipping `brew audit`")
		return false
	}
	return runSelf(append(append([]string{"audit"}, a...), c.name)...) != 0
}
