package cli

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// Cask::Audit (cask/audit.rb) and Cask::Auditor.

type auditCaskOptions struct {
	online, strict, newCask, anyNamed bool
	only, except                      []string
	platforms                         []auditPlatform
}

type caskArtifactDesc struct {
	Key    string `json:"key"`
	Source string `json:"source"`
	Target string `json:"target"`
	Args   any    `json:"args"`
}

// caskDescription is CaskDSL#misebrew_audit_hash.
type caskDescription struct {
	Version             string             `json:"version"`
	VersionSymbol       bool               `json:"version_symbol"`
	SHA256              string             `json:"sha256"`
	URL                 string             `json:"url"`
	URLVerified         string             `json:"url_verified"`
	Homepage            string             `json:"homepage"`
	HomepageBrowsed     string             `json:"homepage_browsed"`
	Name                []string           `json:"name"`
	Desc                string             `json:"desc"`
	Languages           []string           `json:"languages"`
	AutoUpdates         bool               `json:"auto_updates"`
	Artifacts           []caskArtifactDesc `json:"artifacts"`
	RequiresRosetta     bool               `json:"requires_rosetta"`
	Caveats             string             `json:"caveats"`
	DependsOnMacOS      bool               `json:"depends_on_macos"`
	DependsOnLinux      bool               `json:"depends_on_linux"`
	DeprecateBecause    string             `json:"deprecate_because"`
	DisableBecause      string             `json:"disable_because"`
	LivecheckDefined    bool               `json:"livecheck_defined"`
	LivecheckSkip       bool               `json:"livecheck_skip"`
	LivecheckStrategy   string             `json:"livecheck_strategy"`
	LivecheckURL        string             `json:"livecheck_url"`
	LivecheckItemsBlock bool               `json:"livecheck_items_block"`
	LivecheckThrottle   *int               `json:"livecheck_throttle"`
	api                 map[string]any
}

func describeCaskFile(token, full, tap, path string, plat *brewfile.FormulaPlatform) (*caskDescription, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	o := brewfile.FormulaOptions{Name: token, FullName: full, Tap: tap, Path: path, Prefix: paths.BrewPrefix(),
		Cellar: paths.Cellar(), Repository: paths.BrewRepository(), Cache: paths.MiseBrewCacheDir(), Platform: plat}
	out, err := brewfile.DescribeCask(src, o)
	if err != nil {
		return nil, err
	}
	d := &caskDescription{}
	if err := json.Unmarshal([]byte(out), d); err != nil {
		return nil, err
	}
	api, _, err := brewfile.EvalCask(src, o)
	if err == nil {
		_ = json.Unmarshal([]byte(api), &d.api)
	}
	return d, nil
}

func (d *caskDescription) deprecated() bool { return d.api["deprecated"] == true }
func (d *caskDescription) disabled() bool   { return d.api["disabled"] == true }
func (d *caskDescription) onSystem() bool   { return d.api["misebrew_on_system_blocks"] == true }

func (d *caskDescription) has(keys ...string) bool {
	for _, a := range d.Artifacts {
		if contains(keys, a.Key) {
			return true
		}
	}
	return false
}

func (d *caskDescription) count(key string) int {
	n := 0
	for _, a := range d.Artifacts {
		if a.Key == key {
			n++
		}
	}
	return n
}

// installable is Cask#installable_artifact?: an artifact with an install
// phase, or stage_only.
func (d *caskDescription) installable() bool {
	for _, a := range d.Artifacts {
		switch a.Key {
		case "uninstall", "zap", "preflight", "postflight", "uninstall_preflight", "uninstall_postflight",
			"preflight_steps", "postflight_steps", "uninstall_preflight_steps", "uninstall_postflight_steps":
		default:
			return true
		}
	}
	return false
}

type caskAuditor struct {
	token, full, tap, path string
	d                      *caskDescription
	src                    string
	meta                   *tapMeta
	plat                   auditPlatform
	online, strict, newC   bool
	only, except           []string
	errors                 []auditProblem
	downloaded             string
	downloadFailed         bool
	extracted              string
	livecheckResult        string // "", "skip", "auto_detected", "false"
}

func (a *caskAuditor) add(msg string, strictOnly bool) {
	if strictOnly && !a.strict {
		return
	}
	a.errors = append(a.errors, auditProblem{message: msg})
}

func (a *caskAuditor) official() bool {
	return a.tap == "homebrew/cask"
}

var caskAuditMethods = []string{"stanza_requires_uninstall", "single_zap", "required_stanzas", "zap_required", "description", "version_special_characters", "appimage_versioned_target", "no_string_version_latest", "sha256_no_check_if_latest", "sha256_no_check_if_unversioned", "sha256_actually_256", "sha256_invalid", "latest_with_livecheck", "latest_with_auto_updates", "hosting_with_livecheck", "download_url_format", "download_url_is_osdn", "generic_artifacts", "languages", "token", "token_conflicts", "token_bad_words", "download", "livecheck_unneeded_long_version", "signing", "artifact_case", "rosetta", "livecheck_version", "min_os", "github_prerelease_version", "gitlab_prerelease_version", "forgejo_prerelease_version", "github_repository_archived", "gitlab_repository_archived", "forgejo_repository_archived", "github_repository", "gitlab_repository", "bitbucket_repository", "forgejo_repository", "conflicts_with", "denylist", "reverse_migration", "homepage_https_availability", "homepage_domain_age", "self_submission", "livecheck_required", "url_https_availability", "livecheck_https_availability", "cask_path", "deprecate_disable"}

// run is Cask::Audit#run! (public_methods.grep(/^audit_/) lists them in definition order).
func (a *caskAuditor) run() {
	for _, m := range caskAuditMethods {
		if len(a.only) > 0 && !contains(a.only, m) {
			continue
		}
		if contains(a.except, m) {
			continue
		}
		a.runOne(m)
	}
	if a.extracted != "" {
		_ = os.RemoveAll(a.extracted)
	}
}

func (a *caskAuditor) runOne(m string) {
	d := a.d
	latest := d.Version == "latest"
	switch m {
	case "stanza_requires_uninstall":
		if d.has("pkg", "installer") && !d.has("uninstall") {
			a.add("installer and pkg stanzas require an uninstall stanza", false)
		}
	case "single_zap":
		if d.count("zap") > 1 {
			a.add("only a single zap stanza is allowed", false)
		}
	case "required_stanzas":
		for _, s := range []struct{ name, v string }{{"version", d.Version}, {"sha256", d.SHA256}, {"url", d.URL}, {"homepage", d.Homepage}} {
			if s.v == "" {
				a.add("a "+s.name+" stanza is required", false)
			}
		}
		if len(d.Name) == 0 {
			a.add("at least one name stanza is required", false)
		}
		installable := d.installable()
		if !installable && d.onSystem() {
			for _, p := range []auditPlatform{{"macos", "arm64"}, {"macos", "x86_64"}, {"linux", "arm64"}, {"linux", "x86_64"}} {
				if o := a.describeOn(p); o != nil && o.installable() {
					installable = true
					break
				}
			}
		}
		if !installable {
			a.add("at least one installable artifact stanza is required", false)
		}
	case "zap_required":
		if !a.official() || d.deprecated() || d.disabled() || d.has("zap") || strings.Contains(a.src, "zap :not_required") {
			return
		}
		suggestion := "Generate one with `brew generate-zap " + a.token + "`"
		if a.plat.OS == "linux" {
			suggestion = "Add one"
		}
		a.add("Casks must have a `zap` stanza for every OS and architecture they support. "+suggestion+
			" or use `zap :not_required` only if there is nothing to zap. See https://docs.brew.sh/Cask-Cookbook#stanza-zap", false)
	case "description":
		if a.tap == "homebrew/cask" && strings.Contains(a.token, "font-") {
			return
		}
		if strings.TrimSpace(d.Desc) == "" {
			a.add("Cask should have a description. Please add a `desc` stanza.", true)
		}
	case "version_special_characters":
		if d.Version == "" || latest {
			return
		}
		if strings.ContainsAny(d.Version, ":/") {
			a.add("version should not contain colons or slashes", false)
		}
	case "appimage_versioned_target":
		seen := map[string]bool{}
		plats := []auditPlatform{a.plat}
		if d.onSystem() {
			plats = []auditPlatform{{"macos", "arm64"}, {"macos", "x86_64"}, {"linux", "arm64"}, {"linux", "x86_64"}}
		}
		for _, p := range plats {
			o := d
			if p != a.plat {
				if o = a.describeOn(p); o == nil {
					continue
				}
			}
			for _, art := range o.Artifacts {
				if art.Key != "app_image" || art.Target == "" {
					continue
				}
				base := filepath.Base(art.Target)
				if seen[base] || !regexp.MustCompile(`\d+\.\d+\.\d+`).MatchString(base) {
					continue
				}
				seen[base] = true
				a.add("app_image target '"+base+"' should not embed a version; use a version-less `target:` so self-updaters overwrite it in place", false)
			}
		}
	case "no_string_version_latest":
		if d.Version == "latest" && !d.VersionSymbol {
			a.add("you should use version :latest instead of version 'latest'", false)
		}
	case "sha256_no_check_if_latest":
		if d.SHA256 != "" && d.Version != "" && latest && d.SHA256 != "no_check" {
			a.add("you should use sha256 :no_check when version is :latest", false)
		}
	case "sha256_no_check_if_unversioned":
		if d.SHA256 == "" || d.SHA256 == "no_check" {
			return
		}
		if a.urlUnversioned() {
			a.add("Use `sha256 :no_check` when URL is unversioned.", false)
		}
	case "sha256_actually_256":
		if d.SHA256 != "" && d.SHA256 != "no_check" && !regexp.MustCompile(`(?i)\A[0-9a-f]{64}\z`).MatchString(d.SHA256) {
			a.add("sha256 string must be of 64 hexadecimal characters", false)
		}
	case "sha256_invalid":
		const empty = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
		if d.SHA256 == empty {
			a.add("cannot use the sha256 for an empty string: "+empty, false)
		}
	case "latest_with_livecheck":
		if latest && d.LivecheckDefined && !d.LivecheckSkip {
			a.add("Casks with a `livecheck` should not use `version :latest`.", false)
		}
	case "latest_with_auto_updates":
		if latest && d.AutoUpdates {
			a.add("Casks with `version :latest` should not use `auto_updates`.", false)
		}
	case "hosting_with_livecheck":
		if d.deprecated() || d.disabled() || latest || d.URL == "" || d.LivecheckDefined {
			return
		}
		if a.livecheckVersion() == "auto_detected" {
			return
		}
		add := "please add a livecheck. See https://docs.brew.sh/Cask-Cookbook#stanza-livecheck"
		host := urlHost(d.URL)
		switch {
		case regexp.MustCompile(`(?:\A|\.)sourceforge\.net\z`).MatchString(host):
			if a.online {
				a.add("Download is hosted on SourceForge, "+add, false)
			}
		case host == "dl.devmate.com":
			a.add("Download is hosted on DevMate, "+add, false)
		}
	case "download_url_format":
		if d.URL == "" || !regexp.MustCompile(`(?:(?:downloads|\.dl)\.|//)sourceforge`).MatchString(d.URL) {
			return
		}
		if regexp.MustCompile(`\Ahttps://sourceforge\.net/projects/[^/]+/files/latest/download\z`).MatchString(d.URL) {
			return
		}
		if m := regexp.MustCompile(`\Ahttps://downloads\.sourceforge\.net/(project|sourceforge)?`).FindStringSubmatch(d.URL); m != nil && m[1] == "" {
			return
		}
		a.add("SourceForge URL format incorrect. See https://docs.brew.sh/Cask-Cookbook#sourceforge-urls", false)
	case "download_url_is_osdn":
		if d.URL != "" && regexp.MustCompile(`^(?:\w+\.)*osdn\.jp$`).MatchString(urlHost(d.URL)) {
			a.add("OSDN download urls are disabled.", true)
		}
	case "generic_artifacts":
		for _, art := range d.Artifacts {
			if art.Key == "artifact" && !strings.HasPrefix(art.Target, "/") {
				a.add("target must be absolute path for Generic Artifact "+art.Source, false)
			}
		}
	case "languages":
		for _, l := range d.Languages {
			if !localeValid(l) {
				a.add("Locale '"+l+"' is invalid.", false)
			}
		}
	case "token":
		if errs := nameErrors(a.token); len(errs) > 0 {
			a.add(fmt.Sprintf("Cask token '%s' must not contain %s.", a.token, toSentence(errs, "or")), false)
		}
	case "token_conflicts":
		if !a.strict {
			return
		}
		if f := homebrew.LookupFormula(a.token); f != nil && homebrew.FormulaFromCore(f) && f.Name == a.token {
			a.add("cask token conflicts with an existing homebrew/core formula: https://github.com/Homebrew/homebrew-core/blob/HEAD/"+f.RubySourcePath, false)
		}
	case "token_bad_words":
		if !a.newC {
			return
		}
		t := a.token
		if strings.HasSuffix(t, ".app") {
			a.add("cask token contains .app", false)
		}
		if m := regexp.MustCompile(`-(alpha|beta|rc|release-candidate)$`).FindStringSubmatch(t); m != nil && a.official() {
			a.add("cask token contains version designation '"+m[1]+"'", false)
		}
		if strings.HasSuffix(t, "launcher") {
			a.add("cask token mentions launcher", true)
		}
		if strings.HasSuffix(t, "desktop") {
			a.add("cask token mentions desktop", true)
		}
		if hasAnySuffix(t, "mac", "osx", "macos") {
			a.add("cask token mentions platform", true)
		}
		if hasAnySuffix(t, "x86", "32_bit", "x86_64", "64_bit") {
			a.add("cask token mentions architecture", true)
		}
		frameworks := []string{"cocoa", "qt", "gtk", "wx", "java"}
		if !contains(frameworks, t) && hasAnySuffix(t, frameworks...) {
			a.add("cask token mentions framework", true)
		}
	case "download":
		a.fetchDownload()
	case "livecheck_unneeded_long_version":
		if d.Version == "" || d.URL == "" || d.LivecheckStrategy != "sparkle" {
			return
		}
		csv := strings.Split(d.Version, ",")
		if len(csv) < 2 || strings.Contains(d.URL, csv[1]) {
			return
		}
		if len(csv) > 2 && csv[2] != "" && strings.Contains(d.URL, csv[2]) {
			return
		}
		a.add("Download does not require additional version components. Use `&:short_version` in the livecheck", true)
	case "signing":
		a.auditSigning()
	case "artifact_case":
		a.auditArtifactCase()
	case "rosetta":
		a.auditRosetta()
	case "livecheck_version":
		a.livecheckVersion()
	case "min_os":
		a.auditMinOS()
	case "github_prerelease_version", "gitlab_prerelease_version", "forgejo_prerelease_version":
		a.auditPrerelease(strings.TrimSuffix(m, "_prerelease_version"))
	case "github_repository_archived", "gitlab_repository_archived", "forgejo_repository_archived":
		if d.deprecated() || d.disabled() || d.URL == "" {
			return
		}
		service := strings.TrimSuffix(m, "_repository_archived")
		user, repo := a.repoData(forgeRegexps[service])
		if user == "" {
			return
		}
		meta := forgeRepoData(service, user, repo)
		if meta == nil || meta["archived"] != true {
			return
		}
		switch service {
		case "github":
			a.add("GitHub repo is archived", false)
		case "gitlab":
			a.add("GitLab repo is archived", false)
		case "forgejo":
			a.add(fmt.Sprintf("Forgejo repository is archived since %v", meta["archived_at"]), false)
		}
	case "github_repository", "gitlab_repository", "bitbucket_repository", "forgejo_repository":
		if !a.newC || d.URL == "" {
			return
		}
		service := strings.TrimSuffix(m, "_repository")
		user, repo := a.repoData(forgeRegexps[service])
		if user == "" {
			return
		}
		if e := notabilityProblem(service, user, repo); e != "" {
			a.add(e, false)
		}
	case "conflicts_with":
		if !a.official() {
			return
		}
		cw, _ := a.d.api["conflicts_with"].(map[string]any)
		list, _ := cw["cask"].([]any)
		for _, c := range list {
			if homebrew.LookupCask(fmt.Sprint(c)) == nil {
				a.add(fmt.Sprintf("cask conflicts with non-existing cask `%v`", c), false)
			}
		}
	case "denylist":
		if !a.official() {
			return
		}
		reason := ""
		switch {
		case regexp.MustCompile(`^adobe-(?:after|illustrator|indesign|photoshop|premiere)`).MatchString(a.token):
			reason = "Adobe casks were removed because they are too difficult to maintain."
		case a.token == "pharo":
			reason = "Pharo developers maintain their own tap."
		}
		if reason != "" {
			a.add(a.token+" is not allowed: "+reason, false)
		}
	case "reverse_migration":
		if !a.newC || !a.official() || a.meta == nil {
			return
		}
		if _, ok := a.meta.migrations[a.token]; ok {
			a.add(a.token+" is listed in tap_migrations.json", false)
		}
	case "homepage_https_availability":
		if !a.online || d.Homepage == "" || browsedRecently(d.HomepageBrowsed) {
			return
		}
		agents := []string{"browser", "default"}
		if a.exception("simple_user_agent_for_homepage") != nil {
			agents = []string{"curl"}
		}
		a.validateHTTPS(d.Homepage, "homepage URL", agents, true)
	case "homepage_domain_age":
		if !a.newC || !a.official() || d.Homepage == "" {
			return
		}
		if p := newDomainProblem(d.Homepage); p != "" {
			a.add(p, false)
		}
	case "self_submission":
		// SharedAudits.self_submission_problem compares the homepage and URL
		// domains with the pull request's commit email domains, which only
		// exist on Homebrew's CI (GITHUB_EVENT_PATH).
	case "livecheck_required":
		if !a.newC || !a.official() || latest {
			return
		}
		reason := ""
		if d.LivecheckSkip {
			reason = "uses `skip` in its `livecheck` block"
		} else if !d.LivecheckDefined {
			ok := false
			for _, u := range []string{d.URL, d.Homepage} {
				if u != "" && livecheckStrategyFor(u) {
					ok = true
				}
			}
			if !ok {
				reason = "has no URL that `livecheck` can check without a `livecheck` block"
			}
		}
		if reason != "" {
			a.add("New casks must have a working `livecheck` block but this cask "+reason+". See https://docs.brew.sh/Brew-Livecheck", false)
		}
	case "url_https_availability":
		if !a.online || d.URL == "" || a.urlSpec("using") != "" {
			return
		}
		ua := a.urlSpec("user_agent")
		agents := []string{"default"}
		if ua == ":fake" || ua == ":browser" {
			agents = []string{"browser"}
		}
		a.validateHTTPS(d.URL, "binary URL", agents, false)
	case "livecheck_https_availability":
		if !a.online || !d.LivecheckDefined || d.LivecheckURL == "" || strings.HasPrefix(d.LivecheckURL, ":") {
			return
		}
		if strings.Contains(a.src, "post_form:") || strings.Contains(a.src, "post_json:") {
			return
		}
		if strings.HasPrefix(d.LivecheckURL, "https:") && a.livecheckVersion() != "false" {
			return
		}
		a.validateHTTPS(d.LivecheckURL, "livecheck URL", []string{"default", "browser"}, true)
	case "cask_path":
		if a.tap != "homebrew/cask" || a.meta == nil || a.meta.local == "" {
			return
		}
		want := newCaskPath(a.tap, a.token)
		rel, _ := filepath.Rel(a.meta.local, want)
		if !strings.HasSuffix(a.path, want) {
			a.add("Cask should be located in '"+rel+"'", false)
		}
	case "deprecate_disable":
		reasons := []string{"discontinued", "moved_to_mas", "no_longer_available", "no_longer_meets_criteria",
			"unmaintained", "fails_gatekeeper_check", "unreachable"}
		for _, b := range []string{d.DeprecateBecause, d.DisableBecause} {
			if strings.HasPrefix(b, ":") && !contains(reasons, b[1:]) {
				a.add(b[1:]+" is not a valid deprecate! or disable! reason", false)
				return
			}
		}
	}
}

func hasAnySuffix(s string, suffixes ...string) bool {
	for _, x := range suffixes {
		if strings.HasSuffix(s, x) {
			return true
		}
	}
	return false
}

func urlHost(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return p.Hostname()
}

func (a *caskAuditor) urlSpec(k string) string {
	specs, _ := a.d.api["url_specs"].(map[string]any)
	if v, ok := specs[k]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

func (a *caskAuditor) exception(list string, value ...string) any {
	if a.meta == nil {
		return nil
	}
	return a.meta.exception(list, a.token, value...)
}

func (a *caskAuditor) describeOn(p auditPlatform) *caskDescription {
	plat := &brewfile.FormulaPlatform{OS: p.OS, Arch: p.Arch}
	if p.OS == "macos" {
		plat.MacOSVersion = "15"
	}
	d, err := describeCaskFile(a.token, a.full, a.tap, a.path, plat)
	if err != nil {
		return nil
	}
	return d
}

// urlUnversioned is Cask::URL#unversioned?: the source line of the `url`
// stanza interpolates nothing but #{arch}.
func (a *caskAuditor) urlUnversioned() bool {
	line := caskURLLine(a.src, a.d.URL)
	m := regexp.MustCompile(`url\s+"([^"]+)"`).FindStringSubmatch(line)
	if m == nil {
		return false
	}
	u := regexp.MustCompile(`#\{\s*arch\s*\}`).ReplaceAllString(m[1], "")
	return !strings.Contains(u, "#{")
}

// caskURLLine is the `url` line (outside livecheck blocks) that produced u.
func caskURLLine(src, u string) string {
	lines := strings.Split(src, "\n")
	var candidates []string
	depth := -1
	for _, l := range lines {
		indent := len(l) - len(strings.TrimLeft(l, " "))
		t := strings.TrimSpace(l)
		if depth >= 0 {
			if t == "end" && indent == depth {
				depth = -1
			}
			continue
		}
		if regexp.MustCompile(`^livecheck\s+do\b`).MatchString(t) {
			depth = indent
			continue
		}
		if regexp.MustCompile(`^url\s+["']`).MatchString(t) {
			candidates = append(candidates, l)
		}
	}
	for _, c := range candidates {
		m := regexp.MustCompile(`url\s+"([^"]+)"`).FindStringSubmatch(c)
		if m == nil {
			continue
		}
		parts := regexp.MustCompile(`#\{[^}]*\}`).Split(m[1], -1)
		for i := range parts {
			parts[i] = regexp.QuoteMeta(parts[i])
		}
		if re, err := regexp.Compile(`\A` + strings.Join(parts, ".*") + `\z`); err == nil && re.MatchString(u) {
			return c
		}
	}
	if len(candidates) > 0 {
		return candidates[0]
	}
	return ""
}

// localeValid is Locale.try_parse.
func localeValid(s string) bool {
	if s == "" {
		return false
	}
	rest := s
	scan := func(re string) (string, bool) {
		m := regexp.MustCompile(`\A` + re).FindString(rest)
		if m == "" {
			return "", false
		}
		rest = rest[len(m):]
		return m, true
	}
	sepOK := func() bool {
		sep := strings.HasPrefix(rest, "-")
		if sep {
			rest = rest[1:]
		}
		return !((sep && rest == "") || (!sep && rest != ""))
	}
	if _, ok := scan(`[a-z]{2,3}`); ok && !sepOK() {
		return false
	}
	if _, ok := scan(`[A-Z][a-z]{3}`); ok && !sepOK() {
		return false
	}
	scan(`(?:[A-Z]{2}|\d{3})`)
	return rest == ""
}

func browsedRecently(d string) bool {
	if d == "" {
		return false
	}
	t, err := time.Parse("2006-01-02", d)
	if err != nil {
		return false
	}
	now := time.Now()
	return !t.After(now) && t.AddDate(1, 0, 0).After(now)
}

func (a *caskAuditor) repoData(re *regexp.Regexp) (string, string) {
	if !a.online {
		return "", ""
	}
	for _, u := range []string{a.d.URL, a.d.Homepage} {
		if m := re.FindStringSubmatch(u); m != nil {
			return m[1], strings.TrimSuffix(m[2], ".git")
		}
	}
	return "", ""
}

func (a *caskAuditor) validateHTTPS(u, urlType string, agents []string, checkContent bool) {
	problem := curlCheckHTTPContent(u, urlType, agents, checkContent, a.strict)
	exc := a.exception("secure_connection_audit_skiplist", u)
	if problem != "" {
		if exc == nil {
			a.add(problem, false)
		}
	} else if exc != nil {
		a.add(u+" is in the secure connection audit skiplist but does not need to be skipped", false)
	}
}

func (a *caskAuditor) auditPrerelease(service string) {
	d := a.d
	if d.URL == "" {
		return
	}
	user, repo := a.repoData(regexp.MustCompile(`https?://` + map[string]string{"github": `github\.com`, "gitlab": `gitlab\.com`, "forgejo": `codeberg\.org`}[service] + `/([^/]+)/([^/]+)/?.*`))
	if user == "" {
		return
	}
	exc := ""
	switch service {
	case "github":
		tag := githubTagFromURL(d.URL)
		if tag == "" {
			tag = d.Version
		}
		if v := a.exception("github_prerelease_allowlist"); v != nil {
			exc = fmt.Sprint(v)
		}
		if e := githubReleaseProblem(user, repo, tag, exc, a.token, d.Version); e != "" {
			a.add(e, false)
		}
	case "gitlab":
		tag := ""
		if m := regexp.MustCompile(`^https://gitlab\.com/(?:\w[\w.-]*/){2,}-/archive/([^/]+)/`).FindStringSubmatch(d.URL); m != nil {
			tag = m[1]
		}
		if tag == "" {
			tag = d.Version
		}
		rel := apiJSON(fmt.Sprintf("https://gitlab.com/api/v4/projects/%s%%2F%s/releases/%s", user, repo, url.PathEscape(tag)))
		if rel == nil {
			return
		}
		at, _ := rel["released_at"].(string)
		if t, err := time.Parse(time.RFC3339, at); err == nil && t.After(time.Now()) {
			if v := a.exception("gitlab_prerelease_allowlist"); v == nil || (fmt.Sprint(v) != d.Version && fmt.Sprint(v) != "all") {
				a.add(tag+" is a GitLab pre-release.", false)
			}
		}
	case "forgejo":
		tag := ""
		if m := regexp.MustCompile(`^https://codeberg\.org/[\w-]+/[\w.-]+/archive/(.+)\.(?:tar\.gz|zip)$`).FindStringSubmatch(d.URL); m != nil {
			tag = m[1]
		}
		if tag == "" {
			tag = d.Version
		}
		rel := apiJSON(fmt.Sprintf("https://codeberg.org/api/v1/repos/%s/%s/releases/tags/%s", user, repo, url.PathEscape(tag)))
		if rel != nil && rel["prerelease"] == true {
			if v := a.exception("forgejo_prerelease_allowlist"); v == nil || (fmt.Sprint(v) != d.Version && fmt.Sprint(v) != "all") {
				a.add(tag+" is a Forgejo pre-release.", false)
			}
		}
	}
}

// livecheckVersion is audit_livecheck_version.
func (a *caskAuditor) livecheckVersion() string {
	if a.livecheckResult != "" || !a.online || a.d.Version == "" {
		return a.livecheckResult
	}
	c := homebrew.LookupCask(a.full)
	if c == nil {
		c = homebrew.LookupTapCask(a.full)
	}
	if c == nil {
		c = &homebrew.Cask{Token: a.token, Tap: a.tap, Version: a.d.Version}
	}
	out, _, err := runLivecheckPackage(lcCask(c), brewfile.LivecheckOptions{JSON: true, Quiet: true})
	var m map[string]any
	if err == nil {
		_ = json.Unmarshal([]byte(out), &m)
	}
	if m["status"] == "skipped" || m["misebrew_print_skip"] != nil {
		a.livecheckResult = "skip"
		return a.livecheckResult
	}
	latest := ""
	if v, ok := m["version"].(map[string]any); ok {
		key := "latest"
		if a.d.LivecheckThrottle != nil {
			key = "latest_throttled"
		}
		if s, ok := v[key].(string); ok {
			latest = s
		}
	}
	if latest != "" && latest == a.d.Version {
		a.livecheckResult = "auto_detected"
		return a.livecheckResult
	}
	a.add(fmt.Sprintf("Version '%s' differs from '%s' retrieved by livecheck.", a.d.Version, latest), false)
	a.livecheckResult = "false"
	return a.livecheckResult
}

// fetchDownload is Cask::Download#fetch with checksum verification.
func (a *caskAuditor) fetchDownload() string {
	if a.downloadFailed || !a.online || a.d.URL == "" {
		return ""
	}
	if a.downloaded != "" {
		return a.downloaded
	}
	c := &homebrew.Cask{Token: a.token, Version: a.d.Version, URL: a.d.URL}
	dst := caskCachePath(c)
	sha := a.d.SHA256
	if paths.FileExists(dst) && (sha == "no_check" || strings.EqualFold(fileSHA(dst), sha)) {
		a.downloaded = dst
		return dst
	}
	_ = os.MkdirAll(filepath.Dir(dst), 0o755)
	if sha == "no_check" {
		sha = ""
	}
	if err := download(a.d.URL, dst, sha, false); err != nil {
		a.downloadFailed = true
		a.add(fmt.Sprintf("download not possible: %v", err), false)
		return ""
	}
	a.downloaded = dst
	return dst
}

// extractArtifacts is Audit#extract_artifacts: the download unpacked into a
// temporary directory (nested containers included).
func (a *caskAuditor) extractArtifacts() string {
	if !a.online || a.downloadFailed {
		return ""
	}
	if a.extracted != "" {
		return a.extracted
	}
	if !a.d.has("pkg", "app", "binary", "installer", "suite", "artifact", "colorpicker", "prefpane", "mdimporter",
		"service", "input_method", "internet_plugin", "audio_unit_plugin", "vst_plugin", "vst3_plugin", "screen_saver") {
		return ""
	}
	file := a.fetchDownload()
	if file == "" {
		return ""
	}
	tmp, err := os.MkdirTemp(buildTemp(), "cask-audit")
	if err != nil {
		return ""
	}
	ui.Ohai("Downloading and extracting artifacts")
	if err := extractDownload(file, tmp, filepath.Base(file)); err != nil {
		ui.Odebug("extract: %v", err)
		_ = os.RemoveAll(tmp)
		return ""
	}
	if cont, _ := a.d.api["container"].(map[string]any); cont != nil {
		if nested, _ := cont["nested"].(string); nested != "" {
			_ = extractDownload(filepath.Join(tmp, nested), tmp, filepath.Base(nested))
		}
	}
	if rn, _ := a.d.api["rename"].([]any); len(rn) > 0 {
		for _, r := range rn {
			m, _ := r.(map[string]any)
			from, _ := m["from"].(string)
			to, _ := m["to"].(string)
			matches, _ := filepath.Glob(filepath.Join(tmp, from))
			if len(matches) > 0 && to != "" {
				_ = os.Rename(matches[0], filepath.Join(tmp, to))
			}
		}
	}
	a.extracted = tmp
	return tmp
}

func (a *caskAuditor) stagedRel(p string) string {
	staged := filepath.Join(paths.BrewPrefix(), "Caskroom", a.token, a.d.Version) + "/"
	p = strings.TrimPrefix(p, "$APPDIR/")
	p = strings.TrimPrefix(p, "/Applications/")
	return strings.TrimPrefix(p, staged)
}

func (a *caskAuditor) artifactPath(art caskArtifactDesc) string {
	if art.Key == "pkg" || art.Key == "installer" {
		if art.Key == "installer" {
			if l, ok := art.Args.([]any); ok && len(l) > 0 {
				if m, ok := l[0].(map[string]any); ok {
					if s, ok := m["manual"].(string); ok {
						return s
					}
					if s, ok := m["script"].(map[string]any); ok {
						return fmt.Sprint(s["executable"])
					}
				}
			}
		}
	}
	return art.Source
}

func (a *caskAuditor) auditArtifactCase() {
	if a.d.URL == "" || !a.online {
		return
	}
	tmp := a.extractArtifacts()
	if tmp == "" {
		return
	}
	for _, art := range a.d.Artifacts {
		if !contains([]string{"pkg", "app", "binary", "installer"}, art.Key) {
			continue
		}
		src := a.stagedRel(a.artifactPath(art))
		if src == "" {
			continue
		}
		comps := strings.Split(filepath.Clean(src), "/")
		cur := tmp
		var onDisk []string
		for _, c := range comps {
			entries, err := os.ReadDir(cur)
			if err != nil {
				break
			}
			match := ""
			for _, e := range entries {
				if e.Name() == c {
					match = c
				}
			}
			if match == "" {
				for _, e := range entries {
					if strings.EqualFold(e.Name(), c) {
						match = e.Name()
						break
					}
				}
			}
			if match == "" {
				break
			}
			onDisk = append(onDisk, match)
			cur = filepath.Join(cur, match)
		}
		if len(onDisk) != len(comps) || strings.Join(onDisk, "/") == strings.Join(comps, "/") {
			continue
		}
		a.add(fmt.Sprintf("Artifact %s does not match the case of the extracted %s; this fails on case-sensitive filesystems.", src, filepath.Join(onDisk...)), false)
	}
}

// plistMainBinary is get_plist_main_binary.
func plistMainBinary(bundle string) string {
	plist := filepath.Join(bundle, "Contents", "Info.plist")
	if !paths.FileExists(plist) {
		return ""
	}
	b := plistValue(plist, "CFBundleExecutable")
	if b == "" {
		return ""
	}
	p := filepath.Join(bundle, "Contents", "MacOS", b)
	if fi, err := os.Stat(p); err == nil && fi.Mode()&0o111 != 0 {
		return p
	}
	return ""
}

func (a *caskAuditor) auditRosetta() {
	if a.d.URL == "" || !a.online || a.plat.OS != "macos" || a.plat.Arch != "arm64" {
		return
	}
	if _, err := exec.LookPath("lipo"); err != nil {
		return
	}
	tmp := a.extractArtifacts()
	if tmp == "" {
		return
	}
	isContainer := a.d.has("app", "pkg")
	mentions := a.d.RequiresRosetta || strings.Contains(a.d.Caveats, "requires Rosetta 2")
	requiresIntel := false
	if do, _ := a.d.api["depends_on"].(map[string]any); do != nil {
		if arches, _ := do["arch"].([]any); arches != nil {
			for _, x := range arches {
				if m, _ := x.(map[string]any); m != nil && fmt.Sprint(m["type"]) == "intel" {
					requiresIntel = true
				}
			}
		}
	}
	tested, anyRosetta := false, false
	for _, art := range a.d.Artifacts {
		if art.Key != "app" && (art.Key != "binary" || isContainer) {
			continue
		}
		tested = true
		path := filepath.Join(tmp, a.stagedRel(art.Source))
		var out []byte
		var err error
		if art.Key == "app" {
			files, _ := filepath.Glob(filepath.Join(path, "Contents", "MacOS", "*"))
			var exes []string
			for _, f := range files {
				if fi, e := os.Stat(f); e == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 && !strings.HasSuffix(f, ".dylib") {
					exes = append(exes, f)
				}
			}
			if len(exes) == 0 {
				a.add("No binaries in App: "+art.Source, false)
				continue
			}
			main := plistMainBinary(path)
			if main == "" {
				main = exes[0]
			}
			out, err = exec.Command("lipo", "-archs", main).CombinedOutput()
		} else {
			out, err = exec.Command("lipo", "-archs", path).CombinedOutput()
		}
		if err != nil {
			continue
		}
		s := string(out)
		if !regexp.MustCompile(`arm64|x86_64`).MatchString(s) {
			a.add("Artifacts architecture is no longer supported by macOS!", false)
			continue
		}
		if !strings.Contains(s, "arm64") && strings.Contains(s, "x86_64") {
			anyRosetta = true
		}
	}
	if !tested {
		return
	}
	switch {
	case anyRosetta && a.newC:
		a.add("New casks must not require Rosetta 2!", false)
	case anyRosetta && !mentions && !requiresIntel:
		a.add("At least one artifact requires Rosetta 2 but this is not indicated by the caveats!", false)
	case !anyRosetta && mentions:
		a.add("No artifacts require Rosetta 2 but the caveats say otherwise!", false)
	}
}

func (a *caskAuditor) auditSigning() {
	if a.d.URL == "" || !a.online {
		return
	}
	if !a.official() {
		return
	}
	reason := a.d.DeprecateBecause
	if a.d.disabled() {
		reason = a.d.DisableBecause
	}
	expected := reason == ":fails_gatekeeper_check"
	if (a.d.deprecated() || a.d.disabled()) && !expected {
		return
	}
	// Quarantine.available?: macOS with the quarantine and assessment tools
	if runtime.GOOS != "darwin" {
		return
	}
	for _, t := range []string{"xattr", "spctl", "codesign"} {
		if _, err := exec.LookPath(t); err != nil {
			return
		}
	}
	skip := a.exception("signing_audit_skiplist", a.plat.Arch) != nil || a.exception("signing_audit_skiplist", "all") != nil
	tmp := a.extractArtifacts()
	if tmp == "" {
		return
	}
	run := func(name string, args ...string) (bool, string) {
		out, err := exec.Command(name, args...).CombinedOutput()
		return err == nil, string(out)
	}
	isContainer := a.d.has("app", "pkg")
	failure := false
	for _, art := range a.d.Artifacts {
		if art.Key == "binary" && isContainer {
			continue
		}
		rel := a.stagedRel(a.artifactPath(art))
		path := filepath.Join(tmp, rel)
		if !paths.FileExists(path) && !paths.IsDir(path) {
			continue
		}
		ok, out := true, ""
		switch art.Key {
		case "pkg":
			ok, out = run("spctl", "--assess", "--type", "install", path)
		case "installer":
			switch strings.ToLower(filepath.Ext(path)) {
			case ".app":
				if _, err := exec.LookPath("gktool"); err != nil {
					continue
				}
				ok, out = run("gktool", "scan", path)
			case ".pkg":
				ok, out = run("spctl", "--assess", "--type", "install", path)
			default:
				continue
			}
		case "binary":
			if b, err := os.ReadFile(path); err == nil && len(b) > 2 && string(b[:2]) == "#!" {
				continue
			}
			ok, out = run("codesign", "--verify", "-R=notarized", "--check-notarization", path)
		case "app", "audio_unit_plugin", "colorpicker", "input_method", "internet_plugin", "mdimporter", "prefpane",
			"screen_saver", "service", "vst3_plugin", "vst_plugin":
			if _, err := exec.LookPath("gktool"); err != nil {
				ui.Opoo("gktool not found, skipping bundle signing audit")
				continue
			}
			ok, out = run("gktool", "scan", path)
		default:
			continue
		}
		if ok {
			continue
		}
		failure = true
		if expected || skip {
			continue
		}
		out = regexp.MustCompile(`\r?Progress: \d+/\d+\n?`).ReplaceAllString(out, "")
		msg := fmt.Sprintf("Signature verification failed for %s:\n%s\n", rel, out)
		msg += "The homebrew/cask tap requires all casks to be signed and notarized by Apple.\nPlease contact the upstream developer and ask them to sign and notarize their software.\n"
		a.add(msg, false)
	}
	if failure {
		return
	}
	if skip {
		a.add("Cask is in the signing audit skiplist, but does not need to be skipped!", false)
	}
	if expected {
		a.add("Cask is deprecated/disabled because it failed Gatekeeper checks but all artifacts now pass!\nRemove the deprecate/disable stanza or update the deprecate/disable reason.\n", false)
	}
}

// macOS names by major version (MacOSVersion::SYMBOLS).
var macOSSymbols = map[string]string{"27": "golden_gate", "26": "tahoe", "15": "sequoia", "14": "sonoma", "13": "ventura",
	"12": "monterey", "11": "big_sur", "10.15": "catalina", "10.14": "mojave", "10.13": "high_sierra",
	"10.12": "sierra", "10.11": "el_capitan"}

func macOSRelease(v string) string {
	parts := strings.Split(v, ".")
	if parts[0] == "10" && len(parts) > 1 {
		return "10." + parts[1]
	}
	return parts[0]
}

func (a *caskAuditor) auditMinOS() {
	if !a.online {
		return
	}
	bundle := ""
	if tmp := a.extractArtifacts(); tmp != "" {
		for _, art := range a.d.Artifacts {
			if art.Key == "installer" || !contains([]string{"app", "pkg", "binary"}, art.Key) {
				continue
			}
			path := filepath.Join(tmp, a.stagedRel(a.artifactPath(art)))
			if art.Key == "pkg" {
				if _, err := exec.LookPath("pkgutil"); err == nil {
					exp := filepath.Join(tmp, "pkg-expanded")
					if exec.Command("pkgutil", "--expand", path, exp).Run() == nil {
						b, _ := os.ReadFile(filepath.Join(exp, "Distribution"))
						if m := regexp.MustCompile(`<os-version\s+min="([^"]+)"`).FindSubmatch(b); m != nil {
							bundle = string(m[1])
							break
						}
					}
				}
			}
			plists, _ := filepath.Glob(filepath.Join(path, "Contents", "Info.plist"))
			_ = filepath.Walk(path, func(p string, fi os.FileInfo, err error) error {
				if err == nil && strings.HasSuffix(p, "/Contents/Info.plist") && p != filepath.Join(path, "Contents", "Info.plist") {
					plists = append(plists, p)
				}
				return nil
			})
			for _, pl := range plists {
				if v := plistValue(pl, "LSMinimumSystemVersion"); v != "" {
					bundle = v
					break
				}
			}
			if bundle != "" {
				break
			}
		}
	}
	sparkle := a.sparkleMinOS()
	normalize := func(v string) string {
		if v == "" || !regexp.MustCompile(`^\d+(\.\d+)*$`).MatchString(v) {
			return ""
		}
		return macOSRelease(v)
	}
	bundle, sparkle = normalize(bundle), normalize(sparkle)
	app := bundle
	if sparkle != "" && (app == "" || version.Compare(sparkle, app) > 0) {
		app = sparkle
	}
	const oldest = "11" // HOMEBREW_MACOS_OLDEST_ALLOWED
	if app == "" || version.Compare(app, oldest) <= 0 {
		return
	}
	declared := ""
	if do, _ := a.d.api["depends_on"].(map[string]any); do != nil {
		if mac, _ := do["macos"].(map[string]any); mac != nil {
			for _, op := range []string{">=", "=="} {
				if l, _ := mac[op].([]any); len(l) > 0 {
					declared = macOSRelease(fmt.Sprint(l[0]))
				}
			}
		}
	}
	if declared != "" && macOSSymbols[declared] == macOSSymbols[app] {
		return
	}
	appSym := macOSSymbols[app]
	if appSym == "" {
		appSym = app
	}
	def := "no minimum macOS version"
	if declared != "" && version.Compare(declared, oldest) > 0 {
		def = "a depends_on stanza with a minimum macOS version of :" + macOSSymbols[declared]
	}
	source := "Upstream"
	if bundle > sparkle {
		source = "Artifact"
	}
	a.add(fmt.Sprintf("%s defined :%s as the minimum macOS version but the cask declared %s", source, appSym, def), false)
}

// sparkleMinOS is cask_sparkle_min_os: the minimum system version of the
// newest item of a Sparkle appcast livecheck.
func (a *caskAuditor) sparkleMinOS() string {
	d := a.d
	if !d.LivecheckDefined || d.LivecheckStrategy != "sparkle" || d.LivecheckURL == "" || d.LivecheckItemsBlock {
		return ""
	}
	u := d.LivecheckURL
	switch u {
	case ":url":
		u = d.URL
	case ":homepage":
		u = d.Homepage
	}
	if strings.HasPrefix(u, ":") {
		return ""
	}
	b, err := homebrew.HttpGet(u, "")
	if err != nil {
		return ""
	}
	best, bestV := "", ""
	for _, item := range regexp.MustCompile(`(?s)<item>(.*?)</item>`).FindAllStringSubmatch(string(b), -1) {
		v := ""
		for _, re := range []string{`sparkle:shortVersionString="([^"]+)"`, `<sparkle:shortVersionString>([^<]+)<`, `sparkle:version="([^"]+)"`, `<sparkle:version>([^<]+)<`} {
			if m := regexp.MustCompile(re).FindStringSubmatch(item[1]); m != nil {
				v = m[1]
				break
			}
		}
		min := ""
		for _, re := range []string{`<sparkle:minimumSystemVersion>([^<]+)<`, `sparkle:minimumSystemVersion="([^"]+)"`} {
			if m := regexp.MustCompile(re).FindStringSubmatch(item[1]); m != nil {
				min = strings.TrimSpace(m[1])
			}
		}
		if v != "" && (bestV == "" || version.Compare(v, bestV) > 0) {
			best, bestV = min, v
		}
	}
	return best
}

// newDomainProblem is SharedAudits.new_domain_problem (RDAP registration
// date of the homepage's domain).
func newDomainProblem(homepage string) string {
	host := strings.TrimPrefix(strings.ToLower(urlHost(homepage)), "www.")
	if host == "" || contains([]string{"github.com", "gitlab.com", "bitbucket.org", "codeberg.org", "sourceforge.net"}, host) ||
		strings.HasSuffix(host, ".github.io") || strings.HasSuffix(host, ".gitlab.io") {
		return ""
	}
	b, err := homebrew.HttpGet("https://data.iana.org/rdap/dns.json", "")
	if err != nil {
		return ""
	}
	var boot struct {
		Services [][][]string `json:"services"`
	}
	if json.Unmarshal(b, &boot) != nil {
		return ""
	}
	labels := strings.Split(host, ".")
	tld := labels[len(labels)-1]
	base := ""
	for _, s := range boot.Services {
		if len(s) == 2 && contains(s[0], tld) {
			for _, u := range s[1] {
				if strings.HasPrefix(u, "https://") {
					base = u
				}
			}
			if base == "" && len(s[1]) > 0 {
				base = s[1][0]
			}
		}
	}
	if base == "" {
		return ""
	}
	base = strings.TrimSuffix(base, "/")
	for len(labels) >= 2 {
		cand := strings.Join(labels, ".")
		out, err := exec.Command("curl", "--silent", "--location", "--max-time", "10", "--header", "Accept: application/rdap+json",
			"--write-out", "\n%{http_code}", base+"/domain/"+cand).Output()
		if err != nil {
			return ""
		}
		s := string(out)
		i := strings.LastIndex(s, "\n")
		code, body := s[i+1:], s[:i]
		if strings.HasPrefix(code, "4") {
			labels = labels[1:]
			continue
		}
		if code != "200" {
			return ""
		}
		var r struct {
			Events []struct {
				Action string `json:"eventAction"`
				Date   string `json:"eventDate"`
			} `json:"events"`
		}
		if json.Unmarshal([]byte(body), &r) != nil {
			return ""
		}
		for _, e := range r.Events {
			if e.Action != "registration" {
				continue
			}
			t, err := time.Parse(time.RFC3339, e.Date)
			if err != nil {
				if t, err = time.Parse("2006-01-02", e.Date[:min(10, len(e.Date))]); err != nil {
					return ""
				}
			}
			days := int(time.Since(t).Hours() / 24)
			if days < 90 {
				return fmt.Sprintf("Homepage domain %s was registered %d days ago (at least 90 days required)", cand, days)
			}
		}
		return ""
	}
	return ""
}

// auditCask is dev-cmd/audit.rb#audit_cask with Cask::Auditor.
func auditCask(c *homebrew.Cask, o auditCaskOptions) []auditProblem {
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
		return []auditProblem{{message: err.Error()}}
	}
	src, _ := os.ReadFile(path)
	plats := o.platforms
	if len(plats) == 0 {
		plats = []auditPlatform{{map[bool]string{true: "macos", false: "linux"}[runtime.GOOS == "darwin"], map[bool]string{true: "arm64", false: "x86_64"}[runtime.GOARCH == "arm64"]}}
	}
	var all []auditProblem
	seen := map[string]bool{}
	for _, p := range plats {
		probe, err := describeCaskFile(c.Token, full, tap, path, &brewfile.FormulaPlatform{OS: p.OS, Arch: p.Arch, MacOSVersion: map[bool]string{true: "15"}[p.OS == "macos"]})
		if err != nil {
			msg := fmt.Sprintf("exception while auditing %s: %v", c.Token, err)
			if !seen[msg] {
				seen[msg] = true
				all = append(all, auditProblem{message: msg})
			}
			continue
		}
		if p.OS != "linux" && probe.DependsOnLinux {
			p.OS = "linux"
		}
		if p.OS == "linux" && probe.DependsOnMacOS {
			p.OS = "macos"
		}
		plat := &brewfile.FormulaPlatform{OS: p.OS, Arch: p.Arch}
		if p.OS == "macos" {
			plat.MacOSVersion = "15"
		}
		d, err := describeCaskFile(c.Token, full, tap, path, plat)
		if err != nil {
			continue
		}
		a := &caskAuditor{token: c.Token, full: full, tap: tap, path: path, d: d, src: string(src), meta: loadTapMeta(tap),
			plat: p, online: o.online || o.newCask, strict: o.strict || o.newCask, newC: o.newCask, only: o.only, except: o.except}
		a.run()
		if len(a.errors) > 0 || o.anyNamed || o.strict {
			if len(a.errors) > 0 {
				fmt.Printf("audit for %s: %s\n", c.Token, ui.Paint(ui.ColorOut, "31", "failed"))
				for _, e := range a.errors {
					fmt.Printf(" %s %s\n", ui.Paint(ui.ColorOut, "31", "-"), e.message)
				}
			}
		}
		for _, e := range a.errors {
			if !seen[e.message] {
				seen[e.message] = true
				all = append(all, e)
			}
		}
	}
	return all
}
