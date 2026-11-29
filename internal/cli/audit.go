package cli

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// `brew audit` (dev-cmd/audit.rb with formula_auditor.rb, resource_auditor.rb,
// tap_auditor.rb and utils/shared_audits.rb). The RuboCop part (`brew style`)
// needs Ruby's own parser and cops, so audits run as with --skip-style.

//go:embed hbdata/spdx.json
var spdxData []byte

var spdxIndex struct {
	Licenses   map[string]bool `json:"licenses"`
	Exceptions []string        `json:"exceptions"`
}

func spdxLoad() {
	if spdxIndex.Licenses == nil {
		_ = json.Unmarshal(spdxData, &spdxIndex)
	}
}

func spdxValidLicense(l string) bool {
	if strings.HasPrefix(l, ":") {
		return contains([]string{":public_domain", ":cannot_represent", ":truncated"}, l)
	}
	spdxLoad()
	_, ok := spdxIndex.Licenses[strings.ToLower(strings.TrimSuffix(l, "+"))]
	return ok
}

func spdxDeprecatedLicense(l string) bool {
	if strings.HasPrefix(l, ":") {
		return false
	}
	spdxLoad()
	return spdxIndex.Licenses[strings.ToLower(strings.TrimSuffix(l, "+"))]
}

func spdxValidException(e string) bool {
	spdxLoad()
	return contains(spdxIndex.Exceptions, strings.ToLower(e))
}

// rubyArray is Array#to_s of strings (and symbols, given as ":name").
func rubyArray(list []string) string {
	var parts []string
	for _, s := range list {
		if strings.HasPrefix(s, ":") {
			parts = append(parts, s)
		} else {
			parts = append(parts, strconv.Quote(s))
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// toSentence is Utils::Text.to_sentence.
func toSentence(items []string, conjunction string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + " " + conjunction + " " + items[1]
	}
	return strings.Join(items[:len(items)-1], ", ") + " " + conjunction + " " + items[len(items)-1]
}

// --- tap metadata ---------------------------------------------------------------

type tapMeta struct {
	name       string
	exceptions map[string]any // audit_exceptions/<list>.json
	renames    map[string]string
	migrations map[string]any
	synced     [][]string
	aliases    []string
	local      string
}

var tapMetaCache = map[string]*tapMeta{}

// tapFile reads a file of a tap: its directory, or GitHub.
func tapFile(tap, rel string) []byte {
	if homebrew.IsLocalTap(tap) {
		b, _ := os.ReadFile(filepath.Join(homebrew.LocalTapPath(tap), filepath.FromSlash(rel)))
		return b
	}
	owner, repo := "Homebrew", "homebrew-core"
	switch tap {
	case "homebrew/core":
	case "homebrew/cask":
		repo = "homebrew-cask"
	default:
		owner, repo = homebrew.TapRepo(tap)
	}
	if owner == "" {
		return nil
	}
	p, err := fetchSourceFile(sourceRef{owner, repo, rel, ""})
	if err != nil {
		return nil
	}
	b, _ := os.ReadFile(p)
	return b
}

func loadTapMeta(tap string) *tapMeta {
	if m, ok := tapMetaCache[tap]; ok {
		return m
	}
	m := &tapMeta{name: tap, exceptions: map[string]any{}}
	if homebrew.IsLocalTap(tap) {
		m.local = homebrew.LocalTapPath(tap)
		entries, _ := os.ReadDir(filepath.Join(m.local, "audit_exceptions"))
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".json") {
				var v any
				if b, err := os.ReadFile(filepath.Join(m.local, "audit_exceptions", e.Name())); err == nil && json.Unmarshal(b, &v) == nil {
					m.exceptions[strings.TrimSuffix(e.Name(), ".json")] = v
				}
			}
		}
		if al, err := os.ReadDir(filepath.Join(m.local, "Aliases")); err == nil {
			for _, a := range al {
				m.aliases = append(m.aliases, a.Name())
			}
		}
	}
	_ = json.Unmarshal(tapFile(tap, "formula_renames.json"), &m.renames)
	_ = json.Unmarshal(tapFile(tap, "tap_migrations.json"), &m.migrations)
	_ = json.Unmarshal(tapFile(tap, "synced_versions_formulae.json"), &m.synced)
	tapMetaCache[tap] = m
	return m
}

// exception is Tap#audit_exception.
func (m *tapMeta) exception(list, name string, value ...string) any {
	v, ok := m.exceptions[list]
	if !ok && m.local == "" {
		var x any
		if json.Unmarshal(tapFile(m.name, "audit_exceptions/"+list+".json"), &x) == nil {
			m.exceptions[list], v, ok = x, x, true
		} else {
			m.exceptions[list] = nil
		}
	}
	if !ok || v == nil {
		return nil
	}
	switch l := v.(type) {
	case []any:
		for _, e := range l {
			if fmt.Sprint(e) == name {
				return true
			}
		}
	case map[string]any:
		e, ok := l[name]
		if !ok {
			return nil
		}
		if len(value) == 0 || value[0] == "" {
			return e
		}
		switch ev := e.(type) {
		case []any:
			for _, x := range ev {
				if fmt.Sprint(x) == value[0] {
					return true
				}
			}
			return nil
		default:
			if fmt.Sprint(ev) == value[0] {
				return true
			}
		}
	}
	return nil
}

// --- the auditor ------------------------------------------------------------------

type auditProblem struct {
	message   string
	corrected bool
}

type formulaAuditor struct {
	f                                        *homebrew.Formula
	d                                        *formulaDescription
	text                                     string
	tap                                      *tapMeta
	newFormula, newInclusive, strict, online bool
	git, core, versioned                     bool
	only, except                             []string
	problems, newProblems                    []auditProblem
	linux                                    bool
}

func (a *formulaAuditor) problem(format string, args ...any) {
	a.problems = append(a.problems, auditProblem{message: fmt.Sprintf(format, args...)})
}

func (a *formulaAuditor) newFormulaProblem(format string, args ...any) {
	a.newProblems = append(a.newProblems, auditProblem{message: fmt.Sprintf(format, args...)})
}

func (a *formulaAuditor) exception(list string, value ...string) any {
	if a.tap == nil {
		return nil
	}
	return a.tap.exception(list, a.f.Name, value...)
}

// auditFormulaMethods is FormulaAuditor#audit_* in definition order (the
// order Ruby's #methods lists them); audit_style is RuboCop's.
var auditFormulaMethods = []string{"file", "synced_versions_formulae", "name", "license", "deps", "node_modules", "conflicts", "gcc_dependency", "glibc", "relicensed_formulae", "versioned_keg_only", "homepage", "homepage_domain_age", "self_submission", "livecheck_required", "duplicate_formula", "bottle_spec", "eol", "wayback_url", "github_repository_archived", "gitlab_repository_archived", "forgejo_repository_archived", "github_repository", "gitlab_repository", "bitbucket_repository", "forgejo_repository", "specs", "stable_version", "revision", "compatibility_version", "dependencies_compatibility_version", "version_scheme", "unconfirmed_checksum_change", "text", "reverse_migration", "prefix_has_contents", "deprecate_disable", "disabled_bottle"}

func (a *formulaAuditor) audit() {
	for _, m := range auditFormulaMethods {
		if a.only != nil && !contains(a.only, m) {
			continue
		}
		if contains(a.except, m) {
			continue
		}
		switch m {
		case "file":
			a.auditFile()
		case "synced_versions_formulae":
			a.auditSynced()
		case "name":
			a.auditName()
		case "license":
			a.auditLicense()
		case "deps":
			a.auditDeps()
		case "node_modules":
			a.auditNodeModules()
		case "conflicts":
			a.auditConflicts()
		case "gcc_dependency":
			if a.core && a.linux && a.linuxOnlyGCCDep() && a.exception("linux_only_gcc_dependency_allowlist") == nil {
				a.problem("Formulae in homebrew/core should not have a Linux-only dependency on GCC.")
			}
		case "homepage_domain_age":
			if a.core && a.newFormula && a.d.Home != "" {
				if p := newDomainProblem(a.d.Home); p != "" {
					a.problem("%s", p)
				}
			}
		case "self_submission":
			// SharedAudits.self_submission_problem needs the pull request's
			// commit email domains (GITHUB_EVENT_PATH on Homebrew's CI).
		case "duplicate_formula":
			a.auditDuplicate()
		case "dependencies_compatibility_version":
			a.auditDependenciesCompat()
		case "glibc":
			a.auditGlibc()
		case "relicensed_formulae":
			a.auditRelicensed()
		case "versioned_keg_only":
			a.auditVersionedKegOnly()
		case "homepage":
			a.auditHomepage()
		case "livecheck_required":
			a.auditLivecheckRequired()
		case "bottle_spec":
			if a.newInclusive && a.core && a.d.BottleDefined() {
				a.newFormulaProblem("New formulae in homebrew/core should not have a `bottle do` block")
			}
		case "eol":
			a.auditEOL()
		case "wayback_url":
			a.auditWayback()
		case "github_repository_archived", "gitlab_repository_archived", "forgejo_repository_archived":
			a.auditArchived(m)
		case "github_repository", "gitlab_repository", "bitbucket_repository", "forgejo_repository":
			a.auditNotability(strings.TrimSuffix(m, "_repository"))
		case "specs":
			a.auditSpecs()
		case "stable_version", "revision", "compatibility_version", "version_scheme", "unconfirmed_checksum_change", "disabled_bottle":
			a.auditHistory(m)
		case "text":
			a.auditText()
		case "reverse_migration":
			if a.strict && a.core && a.tap != nil {
				if _, ok := a.tap.migrations[a.f.Name]; ok {
					a.problem("%s seems to be listed in tap_migrations.json!\nPlease remove %s from present tap & tap_migrations.json\nbefore submitting it to Homebrew/homebrew-%s.\n", a.f.Name, a.f.Name, strings.SplitN(a.tap.name, "/", 2)[1])
				}
			}
		case "prefix_has_contents":
			a.auditPrefixContents()
		case "deprecate_disable":
			a.auditDeprecateDisable()
		}
	}
}

func (d *formulaDescription) BottleDefined() bool { return d.Bottle }

// linuxOnlyGCCDep is linux_only_gcc_dep?: gcc is a dependency on Linux but
// not on any macOS version and architecture.
func (a *formulaAuditor) linuxOnlyGCCDep() bool {
	has := func(d *formulaDescription) bool {
		for _, dep := range d.Deps {
			if dep.Name == "gcc" && !hasTag(dep.Tags, "implicit") {
				return true
			}
		}
		return false
	}
	if !has(a.d) {
		return false
	}
	for _, mv := range []string{"26", "15", "14", "13", "12", "11"} {
		for _, arch := range []string{"arm64", "x86_64"} {
			p := targetPlatform()
			p.OS, p.Arch, p.MacOSVersion = "macos", arch, mv
			if has(describeFormulaFileOn(a.f, a.d.Path, p)) {
				return false
			}
		}
	}
	return true
}

// auditDuplicate is audit_duplicate_formula: another formula with the same
// stable URL.
func (a *formulaAuditor) auditDuplicate() {
	if !a.core || !a.newFormula || a.d.Stable == nil || a.d.Stable.URL == "" {
		return
	}
	for _, raw := range homebrew.FormulaAPI.All() {
		var m struct {
			Name string `json:"name"`
			URLs struct {
				Stable struct {
					URL string `json:"url"`
				} `json:"stable"`
			} `json:"urls"`
		}
		if json.Unmarshal(raw, &m) == nil && m.URLs.Stable.URL == a.d.Stable.URL && m.Name != a.f.Name {
			a.newFormulaProblem("Possible duplicate, this formula has the same stable URL as `%s`", m.Name)
			return
		}
	}
}

func (a *formulaAuditor) auditDependenciesCompat() {
	if !a.core || (!a.git && !a.newInclusive) {
		return
	}
	var prev []string
	if a.git && a.tap != nil && a.tap.local != "" && paths.IsDir(filepath.Join(a.tap.local, ".git")) {
		_, base := a.committedVersionInfo()
		prev = base.deps
	}
	for _, dep := range a.d.Deps {
		if hasTag(dep.Tags, "implicit") || contains(prev, dep.Name) || (dep.Spec != "stable" && a.d.Stable != nil) {
			continue
		}
		g := homebrew.LookupFormula(dep.Name)
		if g == nil || !homebrew.FormulaFromCore(g) {
			continue
		}
		if raw, ok := homebrew.FormulaAPI.Raw(g.Name); ok {
			var m map[string]any
			if json.Unmarshal(raw, &m) == nil && m["compatibility_version"] != nil {
				continue
			}
		}
		a.problem("`%s` should define `compatibility_version 1` now that `%s` depends on it. See https://docs.brew.sh/Formula-Cookbook#compatibility_version.", g.Name, a.f.Name)
	}
}

func (a *formulaAuditor) auditFile() {
	if !a.core || a.tap == nil || a.tap.local == "" {
		return
	}
	if a.versioned {
		unversioned := regexp.MustCompile(`@.*$`).ReplaceAllString(a.f.Name, "")
		if a.tap.renames[unversioned] != "" {
			return
		}
		if homebrew.LookupFormula(unversioned) == nil {
			a.problem("%s is versioned but no %s formula exists", a.f.Name, unversioned)
		}
	}
	want := newFormulaPath(a.tap.name, a.f.Name)
	if want != a.d.Path {
		a.problem("Formula is in wrong path:\n  Expected: %s\n    Actual: %s\n", want, a.d.Path)
	}
}

func (a *formulaAuditor) auditSynced() {
	if a.tap == nil || a.d.Stable == nil {
		return
	}
	for _, group := range a.tap.synced {
		if !contains(group, a.f.Name) {
			continue
		}
		for _, other := range group {
			if other == a.f.Name {
				continue
			}
			if g := homebrew.LookupFormula(other); g != nil && g.Versions.Stable != a.d.Stable.Version {
				a.problem("Version of %s (%s) should match version of %s (%s)", other, g.Versions.Stable, a.f.Name, a.d.Stable.Version)
			}
		}
		break
	}
}

// nameErrors is FormulaNameCaskTokenAuditor#errors.
func nameErrors(t string) []string {
	var e []string
	if regexp.MustCompile(`[A-Z]`).MatchString(t) {
		e = append(e, "uppercase letters")
	}
	if regexp.MustCompile(`\s`).MatchString(t) {
		e = append(e, "whitespace")
	}
	if !isASCII(t) {
		e = append(e, "non-ASCII characters")
	}
	if strings.Contains(t, "--") {
		e = append(e, "double hyphens")
	}
	if strings.HasPrefix(t, "@") {
		e = append(e, "a leading @")
	}
	if strings.HasSuffix(t, "@") {
		e = append(e, "a trailing @")
	}
	if strings.HasPrefix(t, "-") {
		e = append(e, "a leading hyphen")
	}
	if strings.HasSuffix(t, "-") {
		e = append(e, "a trailing hyphen")
	}
	if strings.Count(t, "@") > 1 {
		e = append(e, "multiple @ symbols")
	}
	if strings.Contains(t, "-@") {
		e = append(e, "a hyphen followed by an @")
	}
	if strings.Contains(t, "@-") {
		e = append(e, "an @ followed by a hyphen")
	}
	return e
}

func (a *formulaAuditor) auditName() {
	name := a.f.Name
	if errs := nameErrors(name); len(errs) > 0 {
		a.problem("Formula name '%s' must not contain %s.", name, toSentence(errs, "or"))
	}
	if !a.core || !a.strict {
		return
	}
	if disallowedFormulaReason(name) != "" {
		a.problem("'%s' is not allowed in homebrew/core.", name)
	}
	if _, ok := homebrew.AliasIndex[name]; ok {
		a.problem("Formula name conflicts with existing aliases in homebrew/core.")
		return
	}
	if core := loadTapMeta("homebrew/core"); core.renames[name] != "" {
		a.problem("'%s' is reserved as the old name of %s in homebrew/core.", name, core.renames[name])
		return
	}
	if homebrew.LookupCask(name) != nil {
		a.problem("Formula name conflicts with an existing Homebrew/cask cask's token.")
		return
	}
	if a.f.Tap != "" && a.f.Tap != "homebrew/core" {
		if _, ok := homebrew.FormulaAPI.Raw(name); ok {
			a.problem("Formula name conflicts with an existing formula in homebrew/core.")
		}
	}
}

var (
	permittedLicenseMismatches = map[string][]string{
		"AGPL-3.0": {"AGPL-3.0-only", "AGPL-3.0-or-later"}, "GPL-2.0": {"GPL-2.0-only", "GPL-2.0-or-later"},
		"GPL-3.0": {"GPL-3.0-only", "GPL-3.0-or-later"}, "LGPL-2.1": {"LGPL-2.1-only", "LGPL-2.1-or-later"},
		"LGPL-3.0": {"LGPL-3.0-only", "LGPL-3.0-or-later"},
	}
	incompatibleLicenses        = []string{"Aladdin", "CPOL-1.02", "gSOAP-1.3b", "JSON", "MS-LPL", "OPL-1.0"}
	incompatibleLicensePrefixes = []string{"BUSL", "CC-BY-NC", "Elastic", "SSPL"}
)

func (a *formulaAuditor) auditLicense() {
	if len(a.d.LicenseParsed) < 2 || len(a.d.LicenseParsed[0]) == 0 {
		if a.core && !a.d.Dis {
			a.problem("Formulae in homebrew/core must specify a license.")
		}
		return
	}
	licenses, exceptions := a.d.LicenseParsed[0], a.d.LicenseParsed[1]
	var incompat, nonStd, depr, badExc []string
	for _, l := range licenses {
		inc := contains(incompatibleLicenses, l)
		for _, p := range incompatibleLicensePrefixes {
			if strings.HasPrefix(l, p) {
				inc = true
			}
		}
		if inc {
			incompat = append(incompat, l)
		}
		if !spdxValidLicense(l) {
			nonStd = append(nonStd, l)
		}
		if spdxDeprecatedLicense(l) {
			depr = append(depr, l)
		}
	}
	for _, e := range exceptions {
		if !spdxValidException(e) {
			badExc = append(badExc, e)
		}
	}
	if len(incompat) > 0 && a.core {
		a.problem("Formula %s contains incompatible licenses: %s.\nFormulae in homebrew/core must either use a Debian Free Software Guidelines license\nor be released into the public domain: https://docs.brew.sh/Licence-Guidelines\n", a.f.Name, rubyArray(incompat))
	}
	if len(nonStd) > 0 {
		a.problem("Formula %s contains non-standard SPDX licenses: %s.\nFor a list of valid licenses check: https://spdx.org/licenses/\n", a.f.Name, rubyArray(nonStd))
	}
	if (a.strict || a.core) && len(depr) > 0 {
		a.problem("Formula %s contains deprecated SPDX licenses: %s.\nYou may need to add `-only` or `-or-later` for GNU licenses (e.g. `GPL`, `LGPL`, `AGPL`, `GFDL`).\nFor a list of valid licenses check: https://spdx.org/licenses/\n", a.f.Name, rubyArray(depr))
	}
	if len(badExc) > 0 {
		a.problem("Formula %s contains invalid or deprecated SPDX license exceptions: %s.\nFor a list of valid license exceptions check:\n  https://spdx.org/licenses/exceptions-index.html\n", a.f.Name, rubyArray(badExc))
	}
	if !a.online {
		return
	}
	user, repo := a.repoData(regexp.MustCompile(`https?://github\.com/([^/]+)/([^/]+)/?.*`))
	if user == "" || a.d.Stable == nil {
		return
	}
	tag := githubTagFromURL(a.d.Stable.URL)
	if tag == "" {
		tag = a.d.Stable.Specs["tag"]
	}
	u := fmt.Sprintf("https://api.github.com/repos/%s/%s/license", user, repo)
	if tag != "" {
		u += "?ref=" + url.QueryEscape(tag)
	}
	b, err := homebrew.HttpGet(u, "application/vnd.github+json")
	if err != nil {
		return
	}
	var j struct {
		License struct {
			SpdxID string `json:"spdx_id"`
		} `json:"license"`
	}
	if json.Unmarshal(b, &j) != nil || j.License.SpdxID == "" {
		return
	}
	gl := j.License.SpdxID
	if contains(append(append([]string{}, licenses...), "NOASSERTION"), gl) {
		return
	}
	for _, p := range permittedLicenseMismatches[gl] {
		if contains(licenses, p) {
			return
		}
	}
	if a.exception("permitted_formula_license_mismatches") != nil {
		return
	}
	a.problem("Formula license %s does not match GitHub license %s.", rubyArray(licenses), rubyArray([]string{gl}))
}

var reservedTags = []string{"build", "optional", "recommended", "run", "test", "linked", "implicit", "no_linkage"}

// lookupAuditFormula is Formulary.factory for a name: core (or a qualified
// name) first, then the auditing formula's tap, then the other local taps.
func lookupAuditFormula(name, ownTap string) *homebrew.Formula {
	if g := homebrew.LookupFormula(name); g != nil {
		return g
	}
	if strings.Contains(name, "/") {
		return nil
	}
	if ownTap != "" && ownTap != "homebrew/core" {
		if g := homebrew.LookupTapFormula(ownTap + "/" + name); g != nil {
			return g
		}
	}
	for _, t := range homebrew.LocalTaps() {
		if t == ownTap || t == "homebrew/core" {
			continue
		}
		if g := homebrew.LookupTapFormula(t + "/" + name); g != nil {
			return g
		}
	}
	return nil
}

func hasTag(tags []string, t string) bool { return contains(tags, ":"+t) }

// apiRaw is a formula's API record as a map.
func apiRaw(name string) map[string]any {
	raw, ok := homebrew.FormulaAPI.Raw(name)
	if !ok {
		return nil
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

func apiRequirement(m map[string]any, name string) bool {
	rs, _ := m["requirements"].([]any)
	for _, r := range rs {
		if rm, _ := r.(map[string]any); rm != nil && rm["name"] == name {
			return true
		}
	}
	return false
}

func (a *formulaAuditor) specs() []string {
	var out []string
	if a.d.Stable != nil {
		out = append(out, "stable")
	}
	if a.d.Head != nil {
		out = append(out, "head")
	}
	return out
}

func (a *formulaAuditor) specRequires(spec, req string) bool {
	for _, r := range a.d.Requirements {
		if r.Spec == spec && r.Name == req {
			return true
		}
	}
	return false
}

func (a *formulaAuditor) auditDeps() {
	linuxReq := false
	for _, r := range a.d.Requirements {
		if r.Name == "LinuxRequirement" {
			linuxReq = true
		}
	}
	for _, spec := range a.specs() {
		for _, dep := range a.d.Deps {
			if dep.Spec != spec {
				continue
			}
			g := lookupAuditFormula(dep.Name, a.f.Tap)
			if g == nil {
				if strings.Count(dep.Name, "/") == 2 {
					continue // TapFormulaUnavailableError
				}
				a.problem("Can't find dependency '%s'.", dep.Name)
				continue
			}
			gm := apiRaw(g.Name)
			short := dep.Name[strings.LastIndex(dep.Name, "/")+1:]
			if contains(g.Oldnames, short) {
				a.problem("Dependency '%s' was renamed; use new name '%s'.", dep.Name, g.Name)
			}
			if a.core && a.newFormula && !dep.UsesFromMacOS && g.KegOnly && !a.linux && !linuxReq {
				var kr struct {
					Reason string `json:"reason"`
				}
				_ = json.Unmarshal(g.KegOnlyReason, &kr)
				if kr.Reason == ":provided_by_macos" && a.exception("provided_by_macos_depends_on_allowlist", dep.Name) == nil {
					a.newFormulaProblem("Dependency '%s' is provided by macOS; please replace 'depends_on' with 'uses_from_macos'.", dep.Name)
				}
			}
			if !a.core {
				for _, opt := range dep.Tags {
					if strings.HasPrefix(opt, ":") || strings.Contains(opt, " ") {
						continue
					}
					defined := false
					opts, _ := gm["options"].([]any)
					for _, o := range opts {
						if om, _ := o.(map[string]any); om != nil && om["option"] == "--"+opt {
							defined = true
						}
					}
					if !defined {
						a.problem("Dependency '%s' does not define option: %q", dep.Name, opt)
					}
				}
			}
			if a.newFormula && dep.Name == "git" {
				a.problem("Don't use 'git' as a dependency (it's always available)")
			}
			for _, t := range dep.Tags {
				if !strings.HasPrefix(t, ":") {
					continue
				}
				t = t[1:]
				if t == "run" || t == "linked" {
					a.problem("Dependency '%s' is marked as :%s. Remove :%s; it is a no-op.", dep.Name, t, t)
				} else if !contains(reservedTags, t) {
					a.problem("Dependency '%s' is marked as :%s which is not a valid tag.", dep.Name, t)
				}
			}
			if !a.core {
				continue
			}
			if g.Tap != "" && g.Tap != "homebrew/core" {
				a.problem("Dependency '%s' is not in homebrew/core. Formulae in homebrew/core\nshould not have dependencies in external taps.\n", dep.Name)
			}
			if g.Disabled && !a.d.Dis {
				a.problem("Dependency '%s' is disabled but has un-disabled dependents. Either\nun-disable '%s' or disable it and all of its dependents.\n", dep.Name, dep.Name)
			} else if g.Deprecated && !a.d.Depr && !a.d.Dis {
				a.problem("Dependency '%s' is deprecated but has un-deprecated dependents. Either\nun-deprecate '%s' or deprecate it and all of its dependents.\n", dep.Name, dep.Name)
			}
			osReq := ""
			if a.linux && apiRequirement(gm, "macos") && !a.specRequires(spec, "MacOSRequirement") {
				osReq = "macOS"
			} else if !a.linux && apiRequirement(gm, "linux") && !a.specRequires(spec, "LinuxRequirement") {
				osReq = "Linux"
			}
			if osReq != "" {
				a.problem("Dependency '%s' has a %s requirement. Either move the\ndependency inside an `on_%s` block or add `depends_on :%s`.\n", dep.Name, osReq, strings.ToLower(osReq), strings.ToLower(osReq))
			}
			if _, isAlias := homebrew.AliasIndex[dep.Name]; isAlias && !dep.UsesFromMacOS && (dep.Name != "pkg-config" || a.core) {
				a.problem("Dependency '%s' is an alias; use the canonical name '%s'.", dep.Name, homebrew.QualifiedFormulaName(g))
			}
			if hasTag(dep.Tags, "recommended") || hasTag(dep.Tags, "optional") {
				a.problem("Formulae in homebrew/core should not have optional or recommended dependencies")
			}
			if a.linux && dep.Name == "libomp" {
				a.problem("Formulae in homebrew/core should not use 'libomp' on Linux")
			}
		}
		if !a.core {
			continue
		}
		for _, r := range a.d.Requirements {
			if r.Spec == spec && (hasTag(r.Tags, "recommended") || hasTag(r.Tags, "optional")) {
				a.problem("Formulae in homebrew/core should not have optional or recommended requirements")
				break
			}
		}
	}
	if !a.core || a.exception("versioned_dependencies_conflicts_allowlist") != nil || a.linux {
		return
	}
	byBase := map[string][]string{}
	var conflicts []string
	for _, d := range recursiveDeps(a.f, depFilter{}) {
		n := homebrew.BaseName(d)
		base := strings.SplitN(n, "@", 2)[0]
		if a.exception("versioned_formula_dependent_conflicts_allowlist", n) != nil ||
			a.exception("versioned_formula_dependent_conflicts_allowlist", base) != nil {
			continue
		}
		if !contains(byBase[base], n) {
			byBase[base] = append(byBase[base], n)
		}
		if len(byBase[base]) >= 2 {
			for _, x := range byBase[base] {
				if !contains(conflicts, x) {
					conflicts = append(conflicts, x)
				}
			}
		}
	}
	// deprecation_reason (a Symbol) is compared with the reason's message, so
	// only a literal "is a versioned formula" reason keeps the audit going
	if len(conflicts) == 0 || a.d.Dis || (a.d.Depr && a.d.DeprecateBecause != "is a versioned formula") {
		return
	}
	full := homebrew.QualifiedFormulaName(a.f)
	a.problem("%s contains conflicting version recursive dependencies:\n  %s\nView these with `brew deps --tree %s`.\n", full, strings.Join(conflicts, ", "), full)
}

func (a *formulaAuditor) auditNodeModules() {
	if !a.core {
		return
	}
	dir := filepath.Join(paths.OptDir(), a.f.Name, "libexec", "lib", "node_modules")
	if !paths.IsDir(dir) {
		return
	}
	for _, pkg := range []string{"@anthropic-ai/claude-agent-sdk", "@github/copilot"} {
		found := false
		_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.IsDir() && strings.HasSuffix(p, "/"+pkg) {
				found = true
				return filepath.SkipAll
			}
			return nil
		})
		if found {
			a.problem("Formula %s uses %s which has an incompatible license.\nAll installed npm dependencies must satisfy https://docs.brew.sh/Licence-Guidelines\n", a.f.Name, pkg)
		}
	}
}

func (a *formulaAuditor) auditConflicts() {
	if a.tap == nil {
		return
	}
	for _, c := range a.d.Conflicts {
		g := lookupAuditFormula(c.Name, a.f.Tap)
		if g == nil {
			if strings.Count(c.Name, "/") == 2 {
				continue
			}
			a.problem("Can't find conflicting formula %q.", c.Name)
			continue
		}
		gt := g.Tap
		if gt == "" {
			gt = "homebrew/core"
		}
		if gt != a.tap.name {
			continue
		}
		if homebrew.QualifiedFormulaName(g) == homebrew.QualifiedFormulaName(a.f) {
			a.problem("Formula should not conflict with itself")
		}
		if a.tap.renames[c.Name] != "" || contains(a.tap.aliases, c.Name) || (a.core && homebrew.AliasIndex[c.Name] != "") {
			a.problem("Formula conflict should be declared using canonical name (%s) instead of '%s'", g.Name, c.Name)
		}
		found := false
		for _, rc := range g.ConflictsWith {
			if rf := lookupAuditFormula(rc, gt); rf != nil {
				if a.tap.renames[rc] != "" || contains(a.tap.aliases, rc) {
					a.problem("Formula %s conflict should be declared using canonical name (%s) instead of '%s'", g.Name, rf.Name, rc)
				}
				if homebrew.QualifiedFormulaName(rf) == homebrew.QualifiedFormulaName(a.f) {
					found = true
				}
			}
		}
		if !found {
			a.problem("Formula %s should also have a conflict declared with %s", g.Name, a.f.Name)
		}
	}
}

func (a *formulaAuditor) auditGlibc() {
	if !a.core || a.f.Name != "glibc" || a.d.Stable == nil {
		return
	}
	if a.d.Stable.Version == "2.35" || a.d.Stable.Version == "2.39" {
		return
	}
	a.problem("The glibc version must be 2.35, as needed by our CI on Linux. The glibc formula is for users who have a system glibc with a lower version, which allows them to use our Linux bottles, which were compiled against system glibc on CI.")
}

func (a *formulaAuditor) auditRelicensed() {
	if !a.core || a.d.Stable == nil {
		return
	}
	v, ok := a.exception("relicensed_formulae_versions").(string)
	if !ok || version.Compare(a.d.Stable.Version, v) < 0 {
		return
	}
	a.problem("%s was relicensed to a non-open-source license from version %s. It must not be upgraded to version %s or newer.", a.f.Name, v, v)
}

func (a *formulaAuditor) auditVersionedKegOnly() {
	if !a.versioned || !a.core {
		return
	}
	if r := a.d.KegOnlyReason; r != "" {
		if r == "versioned_formula" {
			return
		}
		if (strings.HasPrefix(a.f.Name, "openssl") || strings.HasPrefix(a.f.Name, "libressl")) && (r == "provided_by_macos" || r == "shadowed_by_macos") {
			return
		}
	}
	if a.exception("versioned_keg_only_allowlist") != nil {
		return
	}
	a.problem("Versioned formulae in homebrew/core should use `keg_only :versioned_formula`")
}

func (a *formulaAuditor) auditHomepage() {
	if a.d.Home == "" || !a.online || a.exception("cert_error_allowlist", a.d.Home) != nil {
		return
	}
	if p := curlCheckHTTPContent(a.d.Home, "homepage URL", []string{"browser", "default"}, true, a.strict); p != "" {
		a.problem("%s", p)
	}
}

func (a *formulaAuditor) auditLivecheckRequired() {
	if !a.core || !a.newFormula {
		return
	}
	reason := ""
	if a.d.LivecheckSkip {
		reason = "uses `skip` in its `livecheck` block"
	} else if !a.d.LC {
		checkable := false
		for _, u := range lcCheckableURLs(a.d) {
			if livecheckStrategyFor(u) {
				checkable = true
			}
		}
		if !checkable {
			reason = "has no URL that `livecheck` can check without a `livecheck` block"
		}
	}
	if reason != "" {
		a.newFormulaProblem("New formulae must have a working `livecheck` block but this formula %s. See https://docs.brew.sh/Brew-Livecheck", reason)
	}
}

func lcCheckableURLs(d *formulaDescription) []string {
	var out []string
	if d.Stable != nil {
		out = append(append(out, d.Stable.URL), d.Stable.Mirrors...)
	}
	if d.Head != nil {
		out = append(out, d.Head.URL)
	}
	if d.Home != "" {
		out = append(out, d.Home)
	}
	return out
}

// livecheckStrategyFor is Strategy.from_url(url).any?: a strategy that
// applies without a regex or block.
func livecheckStrategyFor(u string) bool {
	for _, re := range []string{`^https?://(?:www\.apache\.org/dyn/|archive\.apache\.org/dist/|dlcdn\.apache\.org/|downloads\.apache\.org/)`,
		`^https?://bitbucket\.org/.+/(?:get|downloads)/`, `^https?://(?:cpan\.metacpan\.org|www\.cpan\.org)/authors/id`,
		`^https?://static\.crates\.io/crates/`, `^https?://download\.gnome\.org/sources/`,
		`^https?://(?:(?:[^/]+?\.)*gnu\.org/(?:gnu|software)/|ftpmirror\.gnu\.org/)`, `^https?://(?:downloads|hackage)\.haskell\.org`,
		`^https?://(?:[^/]+?\.)*launchpad\.net/`, `^https?://registry\.npmjs\.org/.+?/-/`, `^https?://files\.pythonhosted\.org/packages`,
		`^https?://rubygems\.org/(?:downloads|gems/[^/]+/versions)/`, `^https?://(?:[^/]+?\.)*(?:sourceforge|sf)\.net`,
		`^https?://(?:[^/]+?\.)*(?:x\.org/(?:[^/]+/)*individual|freedesktop\.org/(?:archive|dist|software)|archive\.mesa3d\.org)/`,
		`^git://`, `\.git$`, `^https?://github\.com/[^/]+/[^/]+/(?:archive|releases)/`, `^https?://github\.com/[^/]+/[^/]+$`,
		`^https?://(?:codeberg\.org|gitea\.com)/[^/]+/[^/]+/archive/`, `/-/archive/`} {
		if regexp.MustCompile(re).MatchString(u) {
			return true
		}
	}
	return false
}

func (a *formulaAuditor) auditEOL() {
	if !a.online || !a.core || a.d.Depr || a.d.Dis || a.d.Stable == nil {
		return
	}
	name := a.f.Name
	if a.versioned {
		name = strings.SplitN(name, "@", 2)[0]
	}
	if a.tap != nil && a.tap.exception("eol_date_blocklist", name) != nil {
		return
	}
	tok := version.Tokens(a.d.Stable.Version)
	var meta map[string]any
	for _, cycle := range []string{firstN(tok, 1), firstN(tok, 2)} {
		if cycle == "" {
			continue
		}
		b, err := homebrew.HttpGet("https://endoflife.date/api/v1/products/"+name+"/releases/"+cycle, "")
		if err == nil && json.Unmarshal(b, &meta) == nil {
			break
		}
		meta = nil
	}
	res, _ := meta["result"].(map[string]any)
	if res == nil || res["isEol"] != true {
		return
	}
	msg := "Product is EOL"
	if from, _ := res["eolFrom"].(string); from != "" {
		msg += " since " + from
	}
	a.problem("%s, see https://endoflife.date/%s", msg, name)
}

func firstN(tok []string, n int) string {
	if len(tok) < n {
		return ""
	}
	return strings.Join(tok[:n], ".")
}

func (a *formulaAuditor) auditWayback() {
	if !a.core || a.d.Depr || a.d.Dis {
		return
	}
	re := regexp.MustCompile(`^https?://web\.archive\.org`)
	prefix := "Formula with an Internet Archive Wayback Machine"
	if a.d.Stable != nil && re.MatchString(a.d.Stable.URL) {
		a.problem("%s `url` should be deprecated with `:repo_removed`", prefix)
	}
	if re.MatchString(a.d.Home) {
		a.problem("%s `homepage` should find an alternative `homepage` or be deprecated.", prefix)
	}
	if a.d.Head != nil && re.MatchString(a.d.Head.URL) {
		a.problem("Remove Internet Archive Wayback Machine `head` URL")
	}
}

// repoData is get_repo_data: user and repository from the stable URL,
// homepage or head URL (homebrew/core with --online only).
func (a *formulaAuditor) repoData(re *regexp.Regexp) (string, string) {
	if !a.core || !a.online {
		return "", ""
	}
	for _, u := range []string{a.stableURL(), a.d.Home, a.headURL()} {
		if m := re.FindStringSubmatch(u); m != nil {
			return m[1], strings.TrimSuffix(m[2], ".git")
		}
	}
	return "", ""
}

func (a *formulaAuditor) stableURL() string {
	if a.d.Stable != nil {
		return a.d.Stable.URL
	}
	return ""
}

func (a *formulaAuditor) headURL() string {
	if a.d.Head != nil {
		return a.d.Head.URL
	}
	return ""
}

func apiJSON(u string) map[string]any {
	b, err := homebrew.HttpGet(u, "application/vnd.github+json")
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

var repoDataCache = map[string]map[string]any{}

func forgeRepoData(service, user, repo string) map[string]any {
	key := service + "/" + user + "/" + repo
	if m, ok := repoDataCache[key]; ok {
		return m
	}
	var m map[string]any
	switch service {
	case "github":
		m = apiJSON(fmt.Sprintf("https://api.github.com/repos/%s/%s", user, repo))
	case "gitlab":
		m = apiJSON(fmt.Sprintf("https://gitlab.com/api/v4/projects/%s%%2F%s", user, repo))
		if msg, _ := m["message"].(string); strings.Contains(msg, "404 Project Not Found") {
			m = nil
		}
	case "forgejo":
		m = apiJSON(fmt.Sprintf("https://codeberg.org/api/v1/repos/%s/%s", user, repo))
	case "bitbucket":
		m = apiJSON(fmt.Sprintf("https://api.bitbucket.org/2.0/repositories/%s/%s", user, repo))
	}
	repoDataCache[key] = m
	return m
}

var forgeRegexps = map[string]*regexp.Regexp{
	"github":    regexp.MustCompile(`\Ahttps?://github\.com/([^/]+)/([^/]+)/?.*`),
	"gitlab":    regexp.MustCompile(`\Ahttps?://gitlab\.com/([^/]+)/([^/]+)/?.*`),
	"bitbucket": regexp.MustCompile(`\Ahttps?://bitbucket\.org/([^/]+)/([^/]+)/?.*`),
	"forgejo":   regexp.MustCompile(`\Ahttps?://codeberg\.org/([^/]+)/([^/]+)/?.*`),
}

func (a *formulaAuditor) auditArchived(m string) {
	if a.d.Depr || a.d.Dis || !a.online {
		return
	}
	service := strings.TrimSuffix(m, "_repository_archived")
	user, repo := a.repoData(regexp.MustCompile(`https?://` + map[string]string{"github": `github\.com`, "gitlab": `gitlab\.com`, "forgejo": `codeberg\.org`}[service] + `/([^/]+)/([^/]+)/?.*`))
	if user == "" {
		return
	}
	meta := forgeRepoData(service, user, repo)
	if meta == nil || meta["archived"] != true {
		return
	}
	switch service {
	case "github":
		a.problem("GitHub repository is archived")
	case "gitlab":
		a.problem("GitLab repository is archived")
	case "forgejo":
		a.problem("Forgejo repository is archived since %v", meta["archived_at"])
	}
}

func num(m map[string]any, k string) float64 {
	f, _ := m[k].(float64)
	return f
}

func ageDays(m map[string]any, k string) int {
	s, _ := m[k].(string)
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		if t, err = time.Parse("2006-01-02T15:04:05.999999-07:00", s); err != nil {
			return 10000
		}
	}
	return int(time.Since(t).Hours() / 24)
}

func (a *formulaAuditor) auditNotability(service string) {
	if !a.newFormula {
		return
	}
	user, repo := a.repoData(forgeRegexps[service])
	if user == "" {
		return
	}
	if w := notabilityProblem(service, user, repo); w != "" {
		a.newFormulaProblem("%s", w)
	}
}

// notabilityProblem is SharedAudits.github/gitlab/bitbucket/forgejo.
func notabilityProblem(service, user, repo string) string {
	meta := forgeRepoData(service, user, repo)
	if meta == nil {
		return ""
	}
	switch service {
	case "github":
		if meta["fork"] == true {
			return "GitHub fork (not canonical repository)"
		}
		if num(meta, "forks_count") < 30 && num(meta, "subscribers_count") < 30 && num(meta, "stargazers_count") < 75 {
			return "GitHub repository not notable enough (<30 forks, <30 watchers and <75 stars)"
		}
		if d := ageDays(meta, "created_at"); d < 30 {
			return fmt.Sprintf("GitHub repository too new (%d days old, 30 days required)", d)
		}
	case "gitlab":
		if meta["fork"] == true {
			return "GitLab fork (not canonical repository)"
		}
		if num(meta, "forks_count") < 30 && num(meta, "star_count") < 75 {
			return "GitLab repository not notable enough (<30 forks and <75 stars)"
		}
		if d := ageDays(meta, "created_at"); d < 30 {
			return fmt.Sprintf("GitLab repository too new (%d days old, 30 days required)", d)
		}
	case "forgejo":
		if meta["fork"] == true {
			return "Forgejo fork (not canonical repository)"
		}
		if num(meta, "forks_count") < 30 && num(meta, "watchers_count") < 30 && num(meta, "stars_count") < 75 {
			return "Forgejo repository not notable enough (<30 forks, <30 watchers and <75 stars)"
		}
		if d := ageDays(meta, "created_at"); d < 30 {
			return fmt.Sprintf("Forgejo repository too new (%d days old, 30 days required)", d)
		}
	case "bitbucket":
		if meta["scm"] == "hg" {
			return "Uses deprecated Mercurial support in Bitbucket"
		}
		if meta["parent"] != nil {
			return "Bitbucket fork (not canonical repository)"
		}
		if d := ageDays(meta, "created_on"); d < 30 {
			return fmt.Sprintf("Bitbucket repository too new (%d days old, 30 days required)", d)
		}
		forks := apiJSON(fmt.Sprintf("https://api.bitbucket.org/2.0/repositories/%s/%s/forks", user, repo))
		watchers := apiJSON(fmt.Sprintf("https://api.bitbucket.org/2.0/repositories/%s/%s/watchers", user, repo))
		if forks == nil || watchers == nil || num(forks, "size") >= 30 || num(watchers, "size") >= 75 {
			return ""
		}
		return "Bitbucket repository not notable enough (<30 forks and <75 watchers)"
	}
	return ""
}

func githubTagFromURL(u string) string {
	if m := regexp.MustCompile(`^https://github\.com/[\w-]+/[\w.-]+/archive/refs/tags/(.+)\.(?:tar\.gz|zip)$`).FindStringSubmatch(u); m != nil {
		return m[1]
	}
	if m := regexp.MustCompile(`^https://github\.com/[\w-]+/[\w.-]+/releases/download/([^/]+)/`).FindStringSubmatch(u); m != nil {
		return m[1]
	}
	return ""
}

func (a *formulaAuditor) prereleaseException(list string) string {
	if v := a.exception(list); v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

func (a *formulaAuditor) auditSpecs() {
	if a.d.Head != nil && a.d.Stable == nil && a.core {
		a.problem("HEAD-only (no stable download)")
	}
	for _, s := range []struct {
		label string
		sym   string
		spec  *fdSpec
	}{{"Stable", "stable", a.d.Stable}, {"HEAD", "head", a.d.Head}} {
		if s.spec == nil {
			continue
		}
		except := append([]string{}, a.except...)
		if s.sym == "head" && a.exception("head_non_default_branch_allowlist", s.spec.Specs["branch"]) != nil {
			except = append(except, "head_branch")
		}
		ra := &resourceAuditor{name: a.f.Name, owner: a.f.Name, url: s.spec.URL, mirrors: s.spec.Mirrors, version: s.spec.Version,
			versionSet: !specVersionDetected(s.spec), checksum: s.spec.Checksum, using: s.spec.Using, specs: s.spec.Specs,
			specName: s.sym, online: a.online, strict: a.strict, core: a.core, only: a.only, except: except, a: a}
		for _, p := range ra.run() {
			a.problem("%s: %s", s.label, p)
		}
		for _, r := range s.spec.Resources {
			if r.Name == a.f.Name {
				a.problem("Resource name should be different from the formula name")
			}
			rr := &resourceAuditor{name: r.Name, owner: a.f.Name, url: r.URL, version: r.Version, versionSet: r.Version != "" && version.Detect(r.URL, r.Specs["tag"]) != r.Version,
				checksum: r.Checksum, using: r.Using, specs: r.Specs, specName: s.sym, online: a.online, strict: a.strict,
				core: a.core, only: a.only, except: a.except, a: a}
			for _, p := range rr.run() {
				a.problem("%s resource %q: %s", s.label, r.Name, p)
			}
		}
		for _, p := range s.spec.Patches {
			u, _ := p["url"].(string)
			if u == "" {
				continue
			}
			sum, _ := p["checksum"].(string)
			pr := &resourceAuditor{name: "patch", owner: a.f.Name, url: u, checksum: sum, specName: s.sym, core: a.core, a: a}
			for _, m := range []string{"checksum", "download_strategy"} {
				if contains(a.except, m) || (a.only != nil && !contains(a.only, m)) {
					continue
				}
				if m == "checksum" {
					pr.auditChecksum()
				} else {
					pr.auditDownloadStrategy()
				}
			}
			for _, msg := range pr.problems {
				a.problem("%s patch: %s", s.label, msg)
			}
		}
		hasPatches := false
		for _, p := range s.spec.Patches {
			if p["url"] != nil || p["embedded"] == true {
				hasPatches = true
			}
		}
		if hasPatches && a.newFormula && a.core {
			a.newFormulaProblem("Formulae should not require patches to build. Patches should be submitted and accepted upstream first.")
		}
	}
	if !a.core {
		return
	}
	if a.d.Head != nil && a.versioned && a.exception("versioned_head_spec_allowlist") == nil {
		a.problem("Versioned formulae should not have a `head` spec")
	}
	st := a.d.Stable
	if st == nil || st.URL == "" {
		return
	}
	v := st.Version
	if !regexp.MustCompile(`\d`).MatchString(v) {
		a.problem("Stable: version (%s) is set to a string without a digit", v)
	}
	if strings.HasPrefix(v, "HEAD") {
		a.problem("Stable: non-HEAD version (%s) should not begin with `HEAD`", v)
	}
	urlVersion := version.Parse(st.URL)
	urlTok := version.Tokens(urlVersion)
	minor := 0
	if len(urlTok) > 1 {
		minor, _ = strconv.Atoi(urlTok[1])
	}
	if a.d.LivecheckThrottle != nil && *a.d.LivecheckThrottle > 0 {
		vt := version.Tokens(v)
		patch := 0
		if len(vt) > 2 {
			patch, _ = strconv.Atoi(vt[2])
		}
		if patch%*a.d.LivecheckThrottle != 0 {
			a.problem("Should only be updated every %d releases on multiples of %d", *a.d.LivecheckThrottle, *a.d.LivecheckThrottle)
		}
	}
	vprefix := regexp.MustCompile(`\d+$`).ReplaceAllString(v, "")
	switch u := st.URL; {
	case regexp.MustCompile(`[\d._-](alpha|beta|rc\d)`).MatchString(u):
		m := regexp.MustCompile(`[\d._-](alpha|beta|rc\d)`).FindStringSubmatch(u)
		if a.exception("unstable_allowlist", vprefix) != nil || a.exception("unstable_devel_allowlist", vprefix) != nil {
			return
		}
		a.problem("Stable: version URLs should not contain `%s`", m[1])
	case regexp.MustCompile(`download\.gnome\.org/sources|(?i)ftp\.gnome\.org/pub/GNOME/sources`).MatchString(u):
		if a.exception("gnome_devel_allowlist", firstN(version.Tokens(v), 2)) != nil || a.exception("gnome_devel_allowlist", "all") != nil {
			return
		}
		if version.Compare(urlVersion, "1.0") < 0 || version.Compare(urlVersion, "40.0") >= 0 || minor%2 == 0 {
			return
		}
		a.problem("Stable: version (%s) is a development release", v)
	case regexp.MustCompile(`(?i)isc\.org/isc/bind\d*/`).MatchString(u):
		if minor%2 == 0 {
			return
		}
		a.problem("Stable: version (%s) is a development release", v)
	case regexp.MustCompile(`https?://gitlab\.com/([\w-]+)/([\w-]+)`).MatchString(u):
		m := regexp.MustCompile(`https?://gitlab\.com/([\w-]+)/([\w-]+)`).FindStringSubmatch(u)
		tag := ""
		if t := regexp.MustCompile(`^https://gitlab\.com/(?:\w[\w.-]*/){2,}-/archive/([^/]+)/`).FindStringSubmatch(u); t != nil {
			tag = t[1]
		}
		if tag == "" {
			tag = st.Specs["tag"]
		}
		if tag == "" {
			tag = v
		}
		if a.online {
			rel := apiJSON(fmt.Sprintf("https://gitlab.com/api/v4/projects/%s%%2F%s/releases/%s", m[1], m[2], url.PathEscape(tag)))
			if rel != nil {
				if at, _ := rel["released_at"].(string); at != "" {
					if t, err := time.Parse(time.RFC3339, at); err == nil && t.After(time.Now()) {
						if ex := a.prereleaseException("gitlab_prerelease_allowlist"); ex != v && ex != "all" {
							a.problem("%s is a GitLab pre-release.", tag)
						}
					}
				}
			}
		}
	case regexp.MustCompile(`^https://github\.com/([\w-]+)/([\w-]+)`).MatchString(u):
		m := regexp.MustCompile(`^https://github\.com/([\w-]+)/([\w-]+)`).FindStringSubmatch(u)
		tag := githubTagFromURL(u)
		if tag == "" {
			tag = st.Specs["tag"]
		}
		if a.online && tag != "" {
			if e := githubReleaseProblem(m[1], m[2], tag, a.prereleaseException("github_prerelease_allowlist"), a.f.Name, v); e != "" {
				a.problem("%s", e)
			}
		}
	case regexp.MustCompile(`^https://codeberg\.org/([\w-]+)/([\w-]+)`).MatchString(u):
		m := regexp.MustCompile(`^https://codeberg\.org/([\w-]+)/([\w-]+)`).FindStringSubmatch(u)
		tag := ""
		if t := regexp.MustCompile(`^https://codeberg\.org/[\w-]+/[\w.-]+/archive/(.+)\.(?:tar\.gz|zip)$`).FindStringSubmatch(u); t != nil {
			tag = t[1]
		}
		if tag == "" {
			tag = st.Specs["tag"]
		}
		if a.online && tag != "" {
			rel := apiJSON(fmt.Sprintf("https://codeberg.org/api/v1/repos/%s/%s/releases/tags/%s", m[1], m[2], url.PathEscape(tag)))
			if rel != nil && rel["prerelease"] == true {
				if ex := a.prereleaseException("forgejo_prerelease_allowlist"); ex != v && ex != "all" {
					a.problem("%s is a Forgejo pre-release.", tag)
				}
			}
		}
	}
}

func specVersionDetected(s *fdSpec) bool {
	return s.Version == "" || version.Detect(s.URL, s.Specs["tag"]) == s.Version
}

// githubReleaseProblem is SharedAudits.github_release.
func githubReleaseProblem(user, repo, tag, exception, name, ver string) string {
	rel := apiJSON(fmt.Sprintf("https://api.github.com/repos/%s/%s/releases/tags/%s", user, repo, url.PathEscape(tag)))
	if rel == nil {
		return ""
	}
	if rel["prerelease"] == true && !contains([]string{ver, "all", "any"}, exception) {
		return tag + " is a GitHub pre-release."
	}
	if rel["prerelease"] != true && exception != "" && !contains([]string{ver, "any"}, exception) {
		return fmt.Sprintf("%s is not a GitHub pre-release but '%s' is in the GitHub prerelease allowlist.", tag, name)
	}
	if rel["draft"] == true {
		return tag + " is a GitHub draft."
	}
	return ""
}

func (a *formulaAuditor) auditText() {
	names := map[string]bool{a.f.Name: true}
	for _, al := range a.f.Aliases {
		names[al] = true
	}
	for _, d := range []string{"bin", "sbin"} {
		entries, _ := os.ReadDir(filepath.Join(paths.OptDir(), a.f.Name, d))
		for _, e := range entries {
			names[e.Name()] = true
		}
	}
	var sorted []string
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	for _, n := range sorted {
		for _, cmd := range []string{"system", "shell_output", "pipe_output"} {
			if regexp.MustCompile(`(?s)test do.*` + cmd + `[(\s]+['"]` + regexp.QuoteMeta(n) + `[\s'"]`).MatchString(a.text) {
				a.problem("Fully scope test `%s` calls, e.g.: %s \"#{bin}/%s\"", cmd, cmd, n)
			}
		}
	}
}

func (a *formulaAuditor) auditPrefixContents() {
	keg := homebrew.KegPath(a.f.Name, a.f.PkgVersion())
	if !paths.IsDir(keg) {
		return
	}
	// Keg#empty_installation?: nothing but metafiles and .brew
	entries, _ := os.ReadDir(keg)
	for _, e := range entries {
		n := e.Name()
		if n == ".brew" || n == "INSTALL_RECEIPT.json" || n == "sbom.spdx.json" {
			continue
		}
		if !e.IsDir() && isMetafile(n) {
			continue
		}
		return
	}
	a.problem("The installation seems to be empty. Please ensure the prefix\nis set correctly and expected files are installed.\nThe prefix configure/make argument may be case-sensitive.\n")
}

// isMetafile is Metafiles.copy?.
func isMetafile(name string) bool {
	base := strings.ToLower(name)
	ext := filepath.Ext(base)
	if metafileExtensions[ext] {
		base = strings.TrimSuffix(base, ext)
	}
	for _, m := range []string{"about", "authors", "changelog", "changes", "copying", "copyright", "history", "licence",
		"license", "news", "notes", "notice", "readme", "todo"} {
		if base == m {
			return true
		}
	}
	return false
}

var formulaDeprecateReasons = []string{"does_not_build", "no_license", "repo_archived", "repo_removed", "unmaintained",
	"unreachable", "unsupported", "deprecated_upstream", "versioned_formula", "checksum_mismatch"}

func (a *formulaAuditor) auditDeprecateDisable() {
	for _, b := range []string{a.d.DeprecateBecause, a.d.DisableBecause} {
		if strings.HasPrefix(b, ":") && !contains(formulaDeprecateReasons, strings.TrimPrefix(b, ":")) {
			a.problem("%s is not a valid deprecate! or disable! reason", strings.TrimPrefix(b, ":"))
			return
		}
	}
}

// --- git history (committed_version_info) -----------------------------------------

type versionInfo struct {
	version, checksum, url string
	revision, scheme       *int
	compat                 *int
	set                    bool
	deps                   []string
}

func (a *formulaAuditor) auditHistory(m string) {
	if m == "revision" && a.newFormula && a.d.Rev != 0 {
		a.newFormulaProblem("New formulae should not define a revision.")
	}
	if !a.git || a.tap == nil || a.tap.local == "" || !paths.IsDir(filepath.Join(a.tap.local, ".git")) || a.d.Stable == nil {
		return
	}
	prev, base := a.committedVersionInfo()
	cur := a.d.Stable.Version
	switch m {
	case "stable_version":
		if !base.set {
			return
		}
		if version.Compare(cur, base.version) == 0 && cur != base.version {
			a.problem("Stable: version should not change from %s to %s", base.version, cur)
		} else if version.Compare(cur, base.version) < 0 && prev.scheme != nil && a.d.VersionScheme == *prev.scheme {
			a.problem("Stable: version should not decrease (from %s to %s)", base.version, cur)
		}
	case "revision":
		if !base.set {
			return
		}
		pr, br := 0, 0
		if prev.revision != nil {
			pr = *prev.revision
		}
		if base.revision != nil {
			br = *base.revision
		}
		curRev := a.d.Rev
		switch {
		case (prev.version != base.version || cur != base.version) && curRev != 0 && curRev == br && curRev == pr:
			a.problem("`revision %d` should be removed", curRev)
		case cur == prev.version && prev.revision != nil && curRev < pr:
			a.problem("`revision` should not decrease (from %d to %d)", pr, curRev)
		case base.revision != nil && curRev > br+1:
			a.problem("`revision` should only increment by 1")
		}
	case "compatibility_version":
		if !base.set {
			return
		}
		pc := 0
		if base.compat != nil {
			pc = *base.compat
		}
		cc := pc
		if a.d.Compat != nil {
			cc = *a.d.Compat
		}
		if cc < pc {
			a.problem("`compatibility_version` should not decrease from %d to %d", pc, cc)
		} else if cc > pc+1 {
			a.problem("`compatibility_version` should only increment by 1")
		}
	case "version_scheme":
		if base.scheme == nil {
			return
		}
		if a.d.VersionScheme < *base.scheme {
			a.problem("`version_scheme` should not decrease (from %d to %d)", *base.scheme, a.d.VersionScheme)
		} else if a.d.VersionScheme > *base.scheme+1 {
			a.problem("`version_scheme` should only increment by 1")
		}
	case "unconfirmed_checksum_change":
		if base.set && cur == base.version && a.d.Stable.URL == base.url && a.d.Stable.Checksum != "" && base.checksum != "" && a.d.Stable.Checksum != base.checksum {
			a.problem("stable sha256 changed without the url/version also changing; please create an issue upstream to rule out malicious circumstances and to find out why the file changed.")
		}
	case "disabled_bottle":
		if !a.d.Dis || !a.d.BottleDefined() {
			return
		}
		if base.set {
			bv := base.version
			if base.revision != nil && *base.revision > 0 {
				bv += "_" + strconv.Itoa(*base.revision)
			}
			pv := cur
			if a.d.Rev > 0 {
				pv += "_" + strconv.Itoa(a.d.Rev)
			}
			if bv != pv {
				a.problem("Disabled formulae are not rebottled: remove the bottle block when changing the version or revision (from %s to %s), e.g. `brew bump-revision --remove-bottle-block`.", bv, pv)
			}
		}
	}
}

func (a *formulaAuditor) committedVersionInfo() (versionInfo, versionInfo) {
	var prev, base versionInfo
	dir := a.tap.local
	rel, _ := filepath.Rel(dir, a.d.Path)
	ref := "origin/HEAD"
	if out, err := exec.Command("git", "-C", dir, "merge-base", "origin/HEAD", "HEAD").Output(); err == nil && strings.TrimSpace(string(out)) != "" {
		ref = strings.TrimSpace(string(out))
	}
	out, err := exec.Command("git", "-C", dir, "rev-list", "--abbrev-commit", "--remove-empty", ref, "--", rel).Output()
	if err != nil {
		return prev, base
	}
	curRev := a.d.Rev
	for _, rev := range strings.Fields(string(out)) {
		src, err := exec.Command("git", "-C", dir, "show", rev+":"+rel).Output()
		if err != nil || len(src) == 0 {
			continue
		}
		o := formulaOptions(a.f, a.d.Path)
		o.Platform = targetPlatform()
		js, err := describeRaw(src, o)
		if err != nil {
			break
		}
		var h formulaDescription
		if json.Unmarshal([]byte(js), &h) != nil || h.Stable == nil {
			continue
		}
		rv, vs := h.Rev, h.VersionScheme
		prev = versionInfo{version: h.Stable.Version, checksum: h.Stable.Checksum, revision: &rv, scheme: &vs, compat: h.Compat, set: true}
		if !base.set {
			base = prev
			base.url = h.Stable.URL
			for _, d := range h.Deps {
				base.deps = append(base.deps, d.Name)
			}
		}
		if prev.version != "" && a.d.Stable.Version != prev.version {
			break
		}
		if curRev != *prev.revision {
			break
		}
	}
	return prev, base
}

// --- ResourceAuditor ----------------------------------------------------------------

var validOCITag = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,127}$`)

type resourceAuditor struct {
	name, owner, url, version, checksum, using, specName string
	versionSet                                           bool
	mirrors                                              []string
	specs                                                map[string]string
	online, strict, core                                 bool
	only, except                                         []string
	problems                                             []string
	a                                                    *formulaAuditor
}

func (r *resourceAuditor) problem(f string, args ...any) {
	r.problems = append(r.problems, fmt.Sprintf(f, args...))
}

func (r *resourceAuditor) run() []string {
	for _, m := range []string{"version", "download_strategy", "checksum", "resource_name_matches_pypi_package_name_in_url", "urls", "curl_dep_http_mirror", "head_branch"} {
		if r.only != nil && !contains(r.only, m) {
			continue
		}
		if contains(r.except, m) {
			continue
		}
		switch m {
		case "version":
			r.auditVersion()
		case "download_strategy":
			r.auditDownloadStrategy()
		case "checksum":
			r.auditChecksum()
		case "resource_name_matches_pypi_package_name_in_url":
			r.auditPyPIName()
		case "urls":
			r.auditURLs()
		case "head_branch":
			r.auditHeadBranch()
		}
	}
	return r.problems
}

// downloadStrategy is DownloadStrategyDetector's family: "git", "curl", "svn", "hg", "bzr", "cvs", "fossil".
func downloadStrategy(u, using string) string {
	switch using {
	case "git", "svn", "hg", "bzr", "cvs", "fossil", "curl", "homebrew_curl", "nounzip", "post", "curl_post":
		if using == "homebrew_curl" || using == "nounzip" || using == "post" || using == "curl_post" {
			return "curl"
		}
		return using
	}
	switch {
	case regexp.MustCompile(`^https?://.+\.git$|^git://|^git@|^https?://(?:www\.)?(?:github|gitlab)\.com/[^/]+/[^/]+\.git`).MatchString(u),
		regexp.MustCompile(`^https?://git\.sr\.ht/[^/]+/[^/]+$`).MatchString(u):
		return "git"
	case regexp.MustCompile(`^svn\+?|^https?://svn\.`).MatchString(u):
		return "svn"
	case regexp.MustCompile(`^cvs://`).MatchString(u):
		return "cvs"
	case regexp.MustCompile(`^hg://|^https?://(?:.+?\.)?hg\.`).MatchString(u):
		return "hg"
	case regexp.MustCompile(`^bzr://`).MatchString(u):
		return "bzr"
	case regexp.MustCompile(`^fossil://`).MatchString(u):
		return "fossil"
	}
	return "curl"
}

func (r *resourceAuditor) auditVersion() {
	switch {
	case r.version == "":
		r.problem("Missing version")
	case r.name == r.owner && !validOCITag.MatchString(r.version) && r.core:
		r.problem("`version %s` does not match %s", r.version, validOCITag.String())
	case r.versionSet:
		if version.Detect(r.url, r.specs["tag"]) == r.version {
			r.problem("`version %s` is redundant with version scanned from URL", r.version)
		}
	}
}

func (r *resourceAuditor) auditDownloadStrategy() {
	detected := downloadStrategy(r.url, "")
	if (r.using == "git" || detected == "git") && r.specs["tag"] != "" && r.specs["revision"] == "" {
		r.problem("Git should specify `revision:` when a `tag:` is specified.")
	} else if r.version != "HEAD" && !strings.HasPrefix(r.version, "HEAD-") && downloadStrategy(r.url, r.using) == "git" &&
		!regexp.MustCompile(`(?i)\A(?:[0-9a-f]{40}|[0-9a-f]{64})\z`).MatchString(r.specs["revision"]) {
		r.problem("Git should specify a full commit hash in `revision:`.")
	}
	if r.using == "" {
		return
	}
	if r.using == "cvs" {
		if r.specs["module"] == r.name {
			r.problem("Redundant `module:` value in URL")
		}
		if regexp.MustCompile(`:[^/]+$`).MatchString(r.url) {
			mod := r.url[strings.LastIndex(r.url, ":")+1:]
			if mod == r.name {
				r.problem("Redundant CVS module appended to URL")
			} else {
				r.problem("Specify CVS module as `module: \"%s\"` instead of appending it to the URL", mod)
			}
		}
	}
	if detected == downloadStrategy("", r.using) && r.using != "curl" || (r.using == "curl" && detected == "curl") {
		r.problem("Redundant `using:` value in URL")
	}
}

func (r *resourceAuditor) auditChecksum() {
	if r.specName == "head" && (r.version == "HEAD" || strings.HasPrefix(r.version, "HEAD-")) {
		return
	}
	s := downloadStrategy(r.url, r.using)
	if s == "curl" {
		if r.checksum == "" {
			r.problem("Checksum is missing")
		}
		return
	}
	if s == "git" {
		return
	}
	if !r.core {
		return
	}
	r.problem("Use a checksummed archive or a Git commit.")
}

func (r *resourceAuditor) auditPyPIName() {
	if !regexp.MustCompile(`^https?://files\.pythonhosted\.org/packages/`).MatchString(r.url) || r.name == r.owner {
		return
	}
	var pkg string
	if strings.HasSuffix(r.url, ".whl") {
		u, err := url.Parse(r.url)
		if err != nil || u.Path == "" {
			return
		}
		pkg = strings.SplitN(filepath.Base(u.Path), "-", 2)[0]
	} else if m := regexp.MustCompile(`/([^/]+)-`).FindAllStringSubmatch(r.url, -1); m != nil {
		pkg = m[len(m)-1][1]
		if mm := regexp.MustCompile(`/(?P<package_name>[^/]+)-`).FindStringSubmatch(r.url); mm != nil {
			pkg = mm[1]
		}
	}
	pkg = regexp.MustCompile(`[_.]`).ReplaceAllString(pkg, "-")
	if strings.EqualFold(r.name, pkg) {
		return
	}
	r.problem("`resource` name should be '%s' to match the PyPI package name", pkg)
}

func (r *resourceAuditor) auditURLs() {
	urls := append([]string{r.url}, r.mirrors...)
	curlDeps := []string{"curl"}
	if c := homebrew.LookupFormula("curl"); c != nil {
		for _, d := range recursiveDeps(c, depFilter{}) {
			curlDeps = append(curlDeps, homebrew.BaseName(d))
		}
	}
	curlDep := contains(curlDeps, r.owner)
	if runtime.GOOS == "darwin" && r.specName == "stable" && r.owner != "ca-certificates" && curlDep {
		http := false
		for _, u := range urls {
			if strings.HasPrefix(u, "http://") {
				http = true
			}
		}
		if !http {
			r.problem("Should always include at least one HTTP mirror")
		}
	}
	if !r.online {
		return
	}
	for _, u := range urls {
		if !r.strict && contains(r.mirrors, u) {
			continue
		}
		switch downloadStrategy(u, r.using) {
		case "curl":
			if strings.HasPrefix(u, "file") || regexp.MustCompile(`^https?://ftp\.gnu\.org/.+`).MatchString(u) {
				continue
			}
			if !curlDep {
				if p := curlCheckHTTPContent(u, "source URL", []string{"default"}, false, false); p != "" {
					r.problem("%s", p)
				}
			}
		case "git":
			if !gitRemoteExists(u) {
				r.problem("The URL %s is not a valid Git URL", u)
			}
		case "svn":
			if _, err := exec.LookPath("svn"); err == nil && exec.Command("svn", "ls", u, "--depth", "empty").Run() != nil {
				r.problem("The URL %s is not a valid SVN URL", u)
			}
		}
	}
}

var gitRemoteCache = map[string]bool{}

func gitRemoteExists(u string) bool {
	if r, ok := gitRemoteCache[u]; ok {
		return r
	}
	r := gitRemoteExistsUncached(u)
	gitRemoteCache[u] = r
	return r
}

func gitRemoteExistsUncached(u string) bool {
	cmd := exec.Command("git", "ls-remote", "--end-of-options", u, "HEAD")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	return cmd.Run() == nil
}

func (r *resourceAuditor) auditHeadBranch() {
	if !r.online || r.specName != "head" || r.specs["tag"] != "" || r.specs["revision"] != "" || r.name != r.owner || !strings.HasSuffix(r.url, ".git") {
		return
	}
	if !gitRemoteExists(r.url) {
		return
	}
	out, _ := exec.Command("git", "ls-remote", "--symref", "--end-of-options", r.url, "HEAD").Output()
	detected := ""
	if m := regexp.MustCompile(`ref: refs/heads/(.*?)\s+HEAD`).FindStringSubmatch(string(out)); m != nil {
		detected = m[1]
	}
	if r.specs["branch"] == "" {
		r.problem("Git `head` URL must specify a branch name")
		return
	}
	if !r.core || r.specs["branch"] == detected {
		return
	}
	r.problem("To use a non-default HEAD branch, add the formula to `head_non_default_branch_allowlist.json`.")
}

// curlCheckHTTPContent is Utils::Curl#curl_check_http_content (status,
// HTTPS availability and redirects; not the full content comparison).
var httpCheckCache = map[string]string{}

func curlCheckHTTPContent(u, urlType string, agents []string, checkContent, strict bool) string {
	key := u + "\x00" + urlType + "\x00" + strings.Join(agents, ",")
	if r, ok := httpCheckCache[key]; ok {
		return r
	}
	r := curlCheckHTTPContentUncached(u, urlType, agents, checkContent, strict)
	httpCheckCache[key] = r
	return r
}

func curlCheckHTTPContentUncached(u, urlType string, agents []string, checkContent, strict bool) string {
	if !strings.HasPrefix(u, "http") {
		return ""
	}
	head := func(target, agent string) (status, final string, ok bool) {
		ua := homebrewCurlUA()
		if agent == "browser" {
			ua = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/27.0 Safari/605.1.15"
		}
		out, err := exec.Command("curl", "--disable", "--globoff", "--silent", "--location", "--max-redirs", "5",
			"--connect-timeout", "15", "--max-time", "25", "--user-agent", ua, "--header", "Accept-Language: en",
			"--output", os.DevNull, "--write-out", "%{http_code} %{url_effective}", "--", target).Output()
		f := strings.Fields(string(out))
		if len(f) < 2 {
			return "", "", err == nil
		}
		return f[0], f[1], true
	}
	okStatus := func(s string) bool { return strings.HasPrefix(s, "2") }
	secure := strings.Replace(u, "http:", "https:", 1)
	secureOK, secureFinal := false, ""
	if u != secure {
		for _, ag := range agents {
			if s, fin, _ := head(secure, ag); okStatus(s) {
				secureOK, secureFinal, agents = true, fin, []string{ag}
				break
			}
		}
	}
	status, final := "", ""
	for _, ag := range agents {
		status, final, _ = head(u, ag)
		if okStatus(status) {
			break
		}
	}
	if status == "" || status == "000" {
		return fmt.Sprintf("The %s %s is not reachable", urlType, u)
	}
	if !okStatus(status) {
		return fmt.Sprintf("The %s %s is not reachable (HTTP status code %s)", urlType, u, status)
	}
	if strings.HasPrefix(u, "https://") && strings.HasPrefix(final, "http://") && envSet("HOMEBREW_NO_INSECURE_REDIRECT") {
		return fmt.Sprintf("The %s %s redirects back to HTTP", urlType, u)
	}
	if secureOK && strings.HasPrefix(u, "http://") && strings.HasPrefix(secureFinal, "https://") {
		return fmt.Sprintf("The %s %s should use HTTPS rather than HTTP", urlType, u)
	}
	return ""
}

func homebrewCurlUA() string {
	if v := os.Getenv("HOMEBREW_USER_AGENT_CURL"); v != "" {
		return v
	}
	return "Homebrew/5.1.15 curl/8.7.1"
}

// --- TapAuditor -------------------------------------------------------------------

// orderedJSON is a JSON value whose object keys keep their file order.
type orderedJSON struct {
	keys  []string
	value any
}

func decodeOrdered(b []byte) (*orderedJSON, error) {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	o := &orderedJSON{value: v}
	if _, ok := v.(map[string]any); ok {
		dec := json.NewDecoder(bytes.NewReader(b))
		_, _ = dec.Token() // {
		for dec.More() {
			t, err := dec.Token()
			if err != nil {
				break
			}
			o.keys = append(o.keys, fmt.Sprint(t))
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				break
			}
		}
	}
	return o, nil
}

// blankJSON is Object#blank? for a parsed JSON value.
func blankJSON(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case bool:
		return !x
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// auditTap is TapAuditor#audit for a local tap.
func auditTap(tap string, strict bool) []auditProblem {
	var probs []auditProblem
	p := func(f string, a ...any) { probs = append(probs, auditProblem{message: fmt.Sprintf(f, a...)}) }
	dir := homebrew.LocalTapPath(tap)
	var formulae, casks, aliases []string
	if ti := homebrew.LoadTapIndex(tap); ti != nil {
		for n := range ti.Formulae {
			formulae = append(formulae, n)
		}
		for n := range ti.Casks {
			casks = append(casks, n)
		}
	}
	if al, err := os.ReadDir(filepath.Join(dir, "Aliases")); err == nil {
		for _, a := range al {
			aliases = append(aliases, a.Name())
		}
	}
	// audit_json_files (Tap::HOMEBREW_TAP_JSON_FILES)
	for _, pat := range []string{"formula_renames.json", "cask_renames.json", "tap_migrations.json",
		"synced_versions_formulae.json", "disabled_new_usr_local_relocation_formulae.json",
		"audit_exceptions/*.json", "style_exceptions/*.json"} {
		files, _ := filepath.Glob(filepath.Join(dir, pat))
		for _, f := range files {
			var v any
			b, _ := os.ReadFile(f)
			if json.Unmarshal(b, &v) != nil {
				rel, _ := filepath.Rel(dir, f)
				p("%s contains invalid JSON", rel)
			}
		}
	}
	readJSON := func(rel string) *orderedJSON {
		b, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			return nil
		}
		o, err := decodeOrdered(b)
		if err != nil {
			return nil
		}
		return o
	}
	checkList := func(listFile string, list *orderedJSON) {
		if filepath.Ext(listFile) == "" {
			listFile += ".json"
		}
		var names []string
		switch l := list.value.(type) {
		case []any:
			for _, x := range l {
				names = append(names, fmt.Sprint(x))
			}
		case map[string]any:
			names = list.keys
		default:
			p("%s should contain a JSON array\nof formula names or a JSON object mapping formula names to values\n", listFile)
			return
		}
		var bad []string
		for _, n := range names {
			if !contains(formulae, n) && !contains(aliases, n) && !contains(casks, n) {
				bad = append(bad, n)
			}
		}
		if len(bad) > 0 {
			p("%s references\nformulae or casks that are not found in the %s tap.\nInvalid formulae or casks: %s\n", listFile, tap, strings.Join(bad, ", "))
		}
	}
	// read_formula_list_directory: invalid or blank lists are left out
	listDir := func(name string) {
		files, _ := filepath.Glob(filepath.Join(dir, name, "*.json"))
		sort.Strings(files)
		for _, f := range files {
			b, _ := os.ReadFile(f)
			o, err := decodeOrdered(b)
			if err != nil {
				ui.Opoo("%s contains invalid JSON", f)
				continue
			}
			if blankJSON(o.value) {
				continue
			}
			checkList(name+"/"+strings.TrimSuffix(filepath.Base(f), ".json"), o)
		}
	}
	checkRenames := func(listFile string, renames *orderedJSON, valid, validAliases []string) {
		if renames == nil {
			return
		}
		m, _ := renames.value.(map[string]any)
		itemType := "formulae"
		if strings.Contains(listFile, "cask") {
			itemType = "casks"
		}
		var invalidFormat, invalidTargets, chained, conflicts []string
		for _, old := range renames.keys {
			nw := fmt.Sprint(m[old])
			if strings.HasSuffix(old, ".rb") || strings.HasSuffix(nw, ".rb") {
				invalidFormat = append(invalidFormat, fmt.Sprintf("\"%s\": \"%s\"", old, nw))
			}
			if _, ok := m[nw]; !contains(valid, nw) && !contains(validAliases, nw) && !ok {
				invalidTargets = append(invalidTargets, nw)
			}
			if _, ok := m[nw]; ok {
				final, seen := nw, map[string]bool{old: true, nw: true}
				for {
					next, ok := m[final]
					if !ok || next == nil || seen[fmt.Sprint(next)] {
						break
					}
					final = fmt.Sprint(next)
					seen[final] = true
				}
				chained = append(chained, fmt.Sprintf("  \"%s\": \"%s\" (instead of chained rename)", old, final))
			}
			if contains(valid, old) {
				conflicts = append(conflicts, old)
			}
		}
		if len(invalidFormat) > 0 {
			p("%s contains entries with '.rb' file extensions.\nRename entries should use formula/cask names only, without '.rb' extensions.\nInvalid entries: %s\n", listFile, strings.Join(invalidFormat, ", "))
		}
		if len(invalidTargets) > 0 {
			p("%s contains renames to %s that do not exist in the %s tap.\nInvalid targets: %s\n", listFile, itemType, tap, strings.Join(invalidTargets, ", "))
		}
		if len(chained) > 0 {
			p("%s contains chained renames that should be collapsed.\nChained renames don't work automatically; each old name should point directly to the final target:\n%s\n", listFile, strings.Join(chained, "\n"))
		}
		if len(conflicts) > 0 {
			p("%s contains old names that conflict with existing %s in the %s tap.\nRenames only work after the old %s are deleted. Conflicting names: %s\n", listFile, itemType, tap, itemType, strings.Join(conflicts, ", "))
		}
	}
	// audit_tap_formula_lists
	listDir("audit_exceptions")
	listDir("style_exceptions")
	formulaRenames := readJSON("formula_renames.json")
	checkRenames("formula_renames.json", formulaRenames, formulae, aliases)
	checkRenames("cask_renames.json", readJSON("cask_renames.json"), casks, nil)
	if !homebrew.OfficialTap(tap) {
		var auto []any
		b, _ := os.ReadFile(filepath.Join(dir, ".github", "autobump.txt"))
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
				auto = append(auto, l)
			}
		}
		checkList(".github/autobump.txt", &orderedJSON{value: append([]any{}, auto...)})
	}
	var synced []any
	if o := readJSON("synced_versions_formulae.json"); o != nil {
		if groups, ok := o.value.([]any); ok {
			for _, g := range groups {
				if l, ok := g.([]any); ok {
					synced = append(synced, l...)
				} else {
					synced = append(synced, g)
				}
			}
		}
	}
	checkList("synced_versions_formulae", &orderedJSON{value: append([]any{}, synced...)})
	reloc := &orderedJSON{value: []any{}}
	if o := readJSON("disabled_new_usr_local_relocation_formulae.json"); o != nil {
		if _, ok := o.value.([]any); ok {
			reloc = o
		}
	}
	checkList("disabled_new_usr_local_relocation_formulae.json", reloc)
	// audit_aliases_renames_duplicates
	if formulaRenames != nil {
		var dups []string
		m, _ := formulaRenames.value.(map[string]any)
		for _, al := range aliases {
			if _, ok := m[al]; ok {
				dups = append(dups, al)
			}
		}
		if len(dups) > 0 {
			p("The following should either be an alias or a rename, not both: %s", toSentence(dups, "and"))
		}
	}
	return probs
}

// --- the command --------------------------------------------------------------------

type auditResult struct {
	name, path string
	problems   []auditProblem
}

func printAuditProblems(results []auditResult, displayFilename bool) {
	for _, r := range results {
		var lines []string
		for _, p := range r.problems {
			msg := strings.ReplaceAll(strings.TrimRight(p.message, "\n"), "\n", "\n    ")
			status := ""
			if p.corrected {
				status = " " + ui.Paint(ui.ColorOut, "32", "[corrected]")
			}
			lines = append(lines, "* "+msg+status)
		}
		if displayFilename {
			for _, l := range lines {
				fmt.Printf("%s: %s\n", r.path, l)
			}
			continue
		}
		fmt.Println(r.name)
		for _, l := range lines {
			fmt.Println("  " + l)
		}
	}
}

func describeRaw(src []byte, o brewfile.FormulaOptions) (string, error) {
	return brewfile.DescribeFormula(src, o)
}

func cmdAudit(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if o.Has("eval-all") {
		ui.Odie("Calling `brew audit --eval-all` is disabled! Use the default trusted-tap behaviour instead.")
	}
	if o.Has("signing") || o.Has("no-signing") {
		ui.Odie("Calling `brew audit --signing` is disabled! There is no replacement.")
	}
	n := 0
	tapFlag, hasTap := o.Val("tap")
	for _, k := range []bool{o.Has("installed"), o.Has("changed"), hasTap} {
		if k {
			n++
		}
	}
	if n > 1 {
		ui.Odie("Options --installed, --changed and --tap are mutually exclusive.")
	}
	split := func(k string) []string {
		if v, ok := o.Val(k); ok && v != "" {
			return strings.Split(v, ",")
		}
		return nil
	}
	only, except := split("only"), split("except")
	if only != nil && except != nil {
		ui.Odie("Options --only and --except are mutually exclusive.")
	}
	if o.Has("formula", "formulae") && o.Has("cask", "casks") {
		ui.Odie("Options --formula and --cask are mutually exclusive.")
	}
	newFormula := o.Has("new")
	strict := newFormula || o.Has("strict")
	online := newFormula || o.Has("online")
	homebrew.EnsureAPI()
	var formulae []*homebrew.Formula
	var casks []*homebrew.Cask
	switch {
	case o.Has("changed"):
		wd, _ := os.Getwd()
		tap := tapFromPath(wd)
		if tap == "" {
			ui.Odie("`brew audit --changed` must be run inside a tap!")
		}
		dir := homebrew.LocalTapPath(tap)
		out, _ := exec.Command("git", "-C", dir, "diff", "--name-only", "--no-relative", "main").Output()
		for _, f := range strings.Fields(string(out)) {
			if !strings.HasSuffix(f, ".rb") || !paths.FileExists(filepath.Join(dir, f)) {
				continue
			}
			name := strings.TrimSuffix(filepath.Base(f), ".rb")
			if strings.HasPrefix(f, "Casks/") {
				if c := homebrew.LookupTapCask(tap + "/" + name); c != nil {
					casks = append(casks, c)
				}
			} else if g := homebrew.LookupFormula(tap + "/" + name); g != nil {
				formulae = append(formulae, g)
			}
		}
	case hasTap:
		tap := tapArg(tapFlag)
		if ti := homebrew.LoadTapIndex(tap); ti != nil {
			for name := range ti.Formulae {
				if g := homebrew.LookupFormula(tap + "/" + name); g != nil {
					formulae = append(formulae, g)
				}
			}
			for name := range ti.Casks {
				if c := homebrew.LookupTapCask(tap + "/" + name); c != nil {
					casks = append(casks, c)
				}
			}
		}
	case o.Has("installed"):
		for _, n := range homebrew.InstalledFormulae() {
			if g := homebrew.LookupFormula(n); g != nil {
				formulae = append(formulae, g)
			}
		}
		for _, t := range homebrew.InstalledCasks() {
			if c := homebrew.LookupCask(t); c != nil {
				casks = append(casks, c)
			}
		}
	case len(o.Pos) == 0:
		for _, n := range homebrew.FormulaAPI.Names() {
			if g := homebrew.LookupFormula(n); g != nil {
				formulae = append(formulae, g)
			}
		}
	default:
		for _, n := range o.Pos {
			if strings.HasSuffix(n, ".rb") {
				ui.Odie("Calling `brew audit [path ...]` is disabled! Use `brew audit [name ...]` instead.")
			}
			ref := resolvePackage(n, o)
			if ref.f != nil {
				formulae = append(formulae, ref.f)
			} else if ref.c != nil {
				casks = append(casks, ref.c)
			}
		}
	}
	if len(formulae) == 0 && len(casks) == 0 && !hasTap {
		ui.Onoe("No matching formulae or casks to audit!")
		ui.Exit(1)
	}
	// taps of the named packages (or the --tap one)
	taps := map[string]bool{}
	for _, f := range formulae {
		t := f.Tap
		if t == "" {
			t = "homebrew/core"
		}
		taps[t] = true
	}
	if hasTap {
		taps = map[string]bool{tapArg(tapFlag): true}
	}
	var tapResults, formulaResults, caskResults []auditResult
	var tapNames []string
	for t := range taps {
		tapNames = append(tapNames, t)
	}
	sort.Strings(tapNames)
	for _, t := range tapNames {
		if !homebrew.IsLocalTap(t) {
			continue
		}
		if ps := auditTap(t, o.Has("strict")); len(ps) > 0 {
			tapResults = append(tapResults, auditResult{t, homebrew.LocalTapPath(t), ps})
		}
	}
	sort.SliceStable(formulae, func(i, j int) bool {
		return homebrew.QualifiedFormulaName(formulae[i]) < homebrew.QualifiedFormulaName(formulae[j])
	})
	for _, f := range formulae {
		path, err := formulaSource(f)
		if err != nil {
			formulaResults = append(formulaResults, auditResult{homebrew.QualifiedFormulaName(f), "", []auditProblem{{message: err.Error()}}})
			continue
		}
		var probs []auditProblem
		seen := map[string]bool{}
		for _, plat := range auditPlatforms(o) {
			p := targetPlatform()
			p.OS, p.Arch = plat.OS, plat.Arch
			if plat.OS != "macos" {
				p.MacOSVersion = ""
			} else if p.MacOSVersion == "" {
				p.MacOSVersion = "15"
			}
			d := describeFormulaFileOn(f, path, p)
			tap := f.Tap
			if tap == "" {
				tap = "homebrew/core"
			}
			a := &formulaAuditor{f: f, d: d, text: string(d.Raw), tap: loadTapMeta(tap), strict: strict, online: online,
				git: o.Has("git"), only: only, except: except, linux: plat.OS == "linux"}
			a.versioned = strings.Contains(f.Name, "@")
			a.newInclusive = newFormula
			a.newFormula = newFormula && !a.versioned
			a.core = tap == "homebrew/core"
			a.audit()
			for _, p := range append(a.problems, a.newProblems...) {
				if !seen[p.message] {
					seen[p.message] = true
					probs = append(probs, p)
				}
			}
		}
		if len(probs) > 0 {
			formulaResults = append(formulaResults, auditResult{homebrew.QualifiedFormulaName(f), path, probs})
		}
	}
	for _, c := range casks {
		if ps := auditCask(c, auditCaskOptions{online: o.Has("online"), strict: o.Has("strict"), newCask: newFormula,
			only: only, except: except, anyNamed: len(o.Pos) > 0, platforms: auditPlatforms(o)}); len(ps) > 0 {
			name := c.Token
			if c.Tap != "" && c.Tap != "homebrew/cask" {
				name = c.Tap + "/" + c.Token
			}
			path, _ := fetchSourceFile(sourceFor(name, Opts{flags: map[string]string{"cask": ""}}))
			caskResults = append(caskResults, auditResult{name, path, ps})
		}
	}
	df := o.Has("display-filename")
	for _, rs := range [][]auditResult{tapResults, formulaResults, caskResults} {
		printAuditProblems(rs, df)
	}
	count := func(rs []auditResult) int {
		n := 0
		for _, r := range rs {
			n += len(r.problems)
		}
		return n
	}
	total := count(tapResults) + count(formulaResults) + count(caskResults)
	corrected := 0
	if total == 0 {
		return
	}
	var sources []string
	for _, s := range []struct {
		noun string
		n    int
	}{{"formula", len(formulaResults)}, {"cask", len(caskResults)}, {"tap", len(tapResults)}} {
		if s.n > 0 {
			sources = append(sources, ui.Plural(s.n, s.noun))
		}
	}
	summary := ui.Plural(total, "problem")
	if len(sources) > 0 {
		summary += " in " + toSentence(sources, "and")
	}
	summary += " detected"
	if corrected > 0 {
		summary += ", " + ui.Plural(corrected, "problem") + " corrected"
	}
	ui.Onoe("%s.", summary)
	ui.Exit(1)
}

// tapFromPath is Tap.from_path for a directory inside Library/Taps.
func tapFromPath(dir string) string {
	root := filepath.Join(paths.BrewRepository(), "Library", "Taps") + "/"
	if !strings.HasPrefix(dir+"/", root) {
		return ""
	}
	parts := strings.SplitN(strings.TrimPrefix(dir+"/", root), "/", 3)
	if len(parts) < 2 || parts[1] == "" {
		return ""
	}
	return strings.ToLower(parts[0] + "/" + strings.TrimPrefix(parts[1], "homebrew-"))
}

type auditPlatform struct{ OS, Arch string }

// auditPlatforms is args.os_arch_combinations for --os/--arch.
func auditPlatforms(o Opts) []auditPlatform {
	osv, _ := o.Val("os")
	arch, _ := o.Val("arch")
	cur := auditPlatform{map[bool]string{true: "macos", false: "linux"}[runtime.GOOS == "darwin"], map[bool]string{true: "arm64", false: "x86_64"}[runtime.GOARCH == "arm64"]}
	oses := []string{cur.OS}
	if osv == "all" {
		oses = []string{"macos", "linux"}
	} else if osv != "" {
		oses = []string{osv}
	}
	arches := []string{cur.Arch}
	if arch == "all" {
		arches = []string{"arm64", "x86_64"}
	} else if arch != "" {
		arches = []string{map[string]string{"intel": "x86_64", "arm": "arm64"}[arch]}
		if arches[0] == "" {
			arches = []string{arch}
		}
	}
	var out []auditPlatform
	for _, os := range oses {
		for _, a := range arches {
			out = append(out, auditPlatform{os, a})
		}
	}
	return out
}
