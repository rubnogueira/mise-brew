package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/sandbox"
	"github.com/rubnogueira/mise-brew/internal/ui"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// utils/pypi.rb: `brew update-python-resources`, `brew
// formula-python-resources` and `brew create --python` resolve a formula's
// PyPI resources with pip in Homebrew's sandbox.

const pythonhostedPrefix = "https://files.pythonhosted.org/packages/"

// formulaDescription is Formula.misebrew_describe.
type formulaDescription struct {
	Name    string  `json:"name"`
	Stable  *fdSpec `json:"stable"`
	Head    *fdSpec `json:"head"`
	Home    string  `json:"homepage"`
	Desc    string  `json:"desc"`
	License string  `json:"license"`
	Rev     int     `json:"revision"`
	Compat  *int    `json:"compatibility_version"`
	LC      bool    `json:"livecheck"`
	Depr    bool    `json:"deprecated"`
	Dis     bool    `json:"disabled"`
	Pypi    *fdPypi `json:"pypi_packages"`

	VersionScheme     int        `json:"version_scheme"`
	KegOnly           bool       `json:"keg_only"`
	KegOnlyReason     string     `json:"keg_only_reason"`
	Deps              []fdDep    `json:"deps"`
	Requirements      []fdDep    `json:"requirements"`
	Conflicts         []fdDep    `json:"conflicts"`
	DeprecateBecause  string     `json:"deprecate_because"`
	DisableBecause    string     `json:"disable_because"`
	Bottle            bool       `json:"bottle_defined"`
	LivecheckSkip     bool       `json:"livecheck_skip"`
	LivecheckThrottle *int       `json:"livecheck_throttle"`
	LicenseParsed     [][]string `json:"license_parsed"`
	ThrottleRate      *int       `json:"livecheck_throttle_rate"`
	ThrottleDays      *int       `json:"livecheck_throttle_days"`

	Raw     []byte            `json:"-"`
	Path    string            `json:"-"`
	Formula *homebrew.Formula `json:"-"`
}

type fdDep struct {
	Name          string   `json:"name"`
	Tags          []string `json:"tags"`
	Spec          string   `json:"spec"`
	UsesFromMacOS bool     `json:"uses_from_macos"`
	Because       string   `json:"because"`
}

type fdSpec struct {
	URL       string            `json:"url"`
	Checksum  string            `json:"checksum"`
	Version   string            `json:"version"`
	Using     string            `json:"using"`
	Mirrors   []string          `json:"mirrors"`
	Specs     map[string]string `json:"specs"`
	Resources []fdResource      `json:"resources"`
	Patches   []map[string]any  `json:"patches"`
}

type fdResource struct {
	Name      string            `json:"name"`
	URL       string            `json:"url"`
	Checksum  string            `json:"checksum"`
	Version   string            `json:"version"`
	Test      bool              `json:"test"`
	Livecheck bool              `json:"livecheck"`
	LCFormula string            `json:"livecheck_formula"`
	Mirrors   []string          `json:"mirrors"`
	Using     string            `json:"using"`
	Specs     map[string]string `json:"specs"`
}

type fdPypi struct {
	PackageName     *string  `json:"package_name"`
	ExtraPackages   []string `json:"extra_packages"`
	ExcludePackages []string `json:"exclude_packages"`
	Dependencies    []string `json:"dependencies"`
}

// describeFormulaFile evaluates path as name's formula.
func describeFormulaFile(f *homebrew.Formula, path string) *formulaDescription {
	return describeFormulaFileOn(f, path, targetPlatform())
}

func describeFormulaFileOn(f *homebrew.Formula, path string, plat *brewfile.FormulaPlatform) *formulaDescription {
	data, err := os.ReadFile(path)
	if err != nil {
		ui.Odie("%v", err)
	}
	o := formulaOptions(f, path)
	o.Platform = plat
	out, err := brewfile.DescribeFormula(data, o)
	if err != nil {
		ui.Odie("%v", err)
	}
	d := &formulaDescription{Raw: data, Path: path, Formula: f}
	if err := json.Unmarshal([]byte(out), d); err != nil {
		ui.Odie("%s: %v", f.Name, err)
	}
	return d
}

// formulaFileForEdit is the formula's file in a local tap, or (for print-only
// uses) its cached copy.
func formulaFileForEdit(f *homebrew.Formula, mustBeLocal bool) string {
	tap := f.Tap
	if tap == "" {
		tap = "homebrew/core"
	}
	if homebrew.IsLocalTap(tap) {
		return filepath.Join(homebrew.LocalTapPath(tap), filepath.FromSlash(f.RubySourcePath))
	}
	if mustBeLocal {
		return localFormulaFile(f)
	}
	p, err := formulaSource(f)
	if err != nil {
		ui.Odie("%v", err)
	}
	return p
}

func normalizePythonPackage(n string) string {
	return strings.ToLower(regexp.MustCompile(`[-_.]+`).ReplaceAllString(n, "-"))
}

// pyPackage is PyPI::Package.
type pyPackage struct {
	str      string
	isURL    bool
	isPyPI   bool
	name     string
	extras   []string
	version  string
	resolved bool
	python   string
	info     []string // name, url, sha256, version
}

func newPyPackage(s string, isURL bool, python string) *pyPackage {
	return &pyPackage{str: s, isURL: isURL, isPyPI: strings.HasPrefix(s, pythonhostedPrefix), python: python}
}

func (p *pyPackage) valid() bool { return p.isPyPI || !p.isURL }

func (p *pyPackage) metadata() {
	if p.resolved {
		return
	}
	p.resolved = true
	switch {
	case p.isPyPI:
		m := regexp.MustCompile(`^(.+)-([a-z\d.]+?)(?:.tar.gz|.zip)$`).FindStringSubmatch(filepath.Base(p.str))
		if m == nil {
			ui.Odie("Package should be a valid PyPI URL")
		}
		p.name, p.version = normalizePythonPackage(m[1]), m[2]
	case p.isURL:
		out, err := pipOutput(p.python, []string{"install", "-q", "--no-deps", "--dry-run", "--ignore-installed", "--report", "/dev/stdout", p.requirement()}, false)
		if err != nil {
			ui.Odie("Unable to determine metadata for %q because of a failure when running `python -m pip install -q --no-deps --dry-run --ignore-installed --report /dev/stdout %s`.", p.str, p.requirement())
		}
		var rep struct {
			Install []struct {
				Metadata struct {
					Name    string `json:"name"`
					Version string `json:"version"`
				} `json:"metadata"`
			} `json:"install"`
		}
		if json.Unmarshal([]byte(out), &rep) != nil || len(rep.Install) == 0 {
			ui.Odie("Unable to determine metadata for %q.", p.str)
		}
		p.name, p.version = normalizePythonPackage(rep.Install[0].Metadata.Name), rep.Install[0].Metadata.Version
	default:
		name, ver, _ := strings.Cut(p.str, "==")
		if m := regexp.MustCompile(`\[(.+)\]$`).FindStringSubmatch(name); m != nil {
			p.extras = strings.Split(m[1], ",")
			name = regexp.MustCompile(`\[.+\]$`).ReplaceAllString(name, "")
		}
		p.name, p.version = normalizePythonPackage(name), ver
	}
}

func (p *pyPackage) Name() string    { p.metadata(); return p.name }
func (p *pyPackage) Version() string { p.metadata(); return p.version }

func (p *pyPackage) String() string {
	if p.valid() {
		out := p.Name()
		if len(p.extras) > 0 {
			out += "[" + strings.Join(p.extras, ",") + "]"
		}
		if p.Version() != "" {
			out += "==" + p.version
		}
		return out
	}
	return p.str
}

func (p *pyPackage) requirement() string {
	if p.valid() {
		return p.String()
	}
	return p.str
}

// pypiInfo is Package#pypi_info: name, sdist (or pure wheel) URL, sha256 and
// version, or an error text with ignoreErrors.
func (p *pyPackage) pypiInfo(ignoreErrors bool) ([]string, string) {
	if !p.valid() {
		return nil, ""
	}
	if p.info != nil {
		return p.info, ""
	}
	u := "https://pypi.org/pypi/" + p.Name() + "/json"
	if v := p.Version(); v != "" {
		u = "https://pypi.org/pypi/" + p.Name() + "/" + v + "/json"
	}
	b, err := homebrew.HttpGet(u, "")
	if err != nil {
		return nil, ""
	}
	var j struct {
		Info struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"info"`
		URLs []struct {
			PackageType string            `json:"packagetype"`
			Filename    string            `json:"filename"`
			URL         string            `json:"url"`
			Digests     map[string]string `json:"digests"`
		} `json:"urls"`
	}
	if json.Unmarshal(b, &j) != nil {
		return nil, ""
	}
	idx := -1
	for i, d := range j.URLs {
		if d.PackageType == "sdist" {
			idx = i
			break
		}
	}
	if idx < 0 {
		for i, d := range j.URLs {
			if regexp.MustCompile(`[.-]py3[^-]*-none-any.whl$`).MatchString(d.Filename) {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		if ignoreErrors {
			return []string{"", "", "", ""}, "no suitable source distribution on PyPI"
		}
		ui.Onoe("%s exists on PyPI but lacks a suitable source distribution", p.Name())
		return nil, ""
	}
	p.info = []string{normalizePythonPackage(j.Info.Name), j.URLs[idx].URL, j.URLs[idx].Digests["sha256"], j.Info.Version}
	return p.info, ""
}

// pipOutput is PyPI.pip_output: python -m pip in Homebrew's sandbox, with
// the network and only a temporary directory writable.
func pipOutput(python string, pipArgs []string, printStderr bool) (string, error) {
	py := filepath.Join(paths.OptDir(), python, "libexec", "bin", "python")
	if !paths.FileExists(py) {
		py = filepath.Join(paths.OptDir(), python, "bin", "python3")
	}
	if os.Getenv(inSandboxEnv) != "" {
		return "", fmt.Errorf("Python metadata inspection needs Homebrew's sandbox, which cannot run inside another sandbox.")
	}
	dir, err := os.MkdirTemp(buildTemp(), "homebrew-pypi")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir, "PIP_CACHE_DIR=" + dir + "/cache",
		"PIP_CONFIG_FILE=" + os.DevNull, "PIP_REQUIRE_VIRTUALENV=false"}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if regexp.MustCompile(`(?i)\A(?:HOMEBREW_(?:LIBRARY|PREFIX|GIT)|(?:https?|all|no)_proxy)\z`).MatchString(k) {
			env = append(env, kv)
		}
	}
	argv := append([]string{py, "-m", "pip"}, pipArgs...)
	if ok, _ := sandbox.Available(); !ok {
		return "", fmt.Errorf("the sandbox is not available")
	}
	if !sandbox.FullWriteIsolation() {
		ui.Opoo("The sandbox cannot restrict file permissions or ownership.\nPython metadata inspection uses the available sandbox protections.")
	}
	s := newSandbox()
	s.AllowWriteTempAndCache()
	s.AllowWritePath(dir)
	var out bytes.Buffer
	err = s.Run(append([]string{"/bin/sh", "-c", `cd "$1" && shift && exec "$@"`, "pip", dir}, argv...), env, sandbox.RunOptions{Stdout: &out})
	text := strings.ReplaceAll(out.String(), "\r\n", "\n")
	if err != nil {
		if printStderr {
			os.Stderr.WriteString(text)
		}
		return "", err
	}
	// the report is the JSON object in the terminal output
	if i := strings.Index(text, "{"); i >= 0 {
		text = text[i:]
	}
	return text, nil
}

// pipReport is PyPI.pip_report.
func pipReport(pkgs []*pyPackage, python string, printStderr bool, cooldownExempt *pyPackage) []*pyPackage {
	if len(pkgs) == 0 {
		return nil
	}
	var reqs []string
	for _, p := range pkgs {
		if cooldownExempt != nil && p == cooldownExempt && p.valid() {
			if info, _ := p.pypiInfo(false); info != nil && info[1] != "" {
				if len(p.extras) > 0 {
					reqs = append(reqs, fmt.Sprintf("%s[%s] @ %s", info[0], strings.Join(p.extras, ","), info[1]))
				} else {
					reqs = append(reqs, info[1])
				}
				continue
			}
			reqs = append(reqs, p.String())
			continue
		}
		reqs = append(reqs, p.requirement())
	}
	args := append([]string{"install", "-q", "--disable-pip-version-check", "--dry-run", "--ignore-installed",
		"--uploaded-prior-to=P1D", "--report=/dev/stdout"}, reqs...)
	out, err := pipOutput(python, args, printStderr)
	if err != nil {
		var names []string
		for _, p := range pkgs {
			names = append(names, p.String())
		}
		ui.Odie("Unable to determine dependencies for %q because of a failure when running `python -m pip %s`.\nPlease update the resources manually.", strings.Join(names, " "), strings.Join(args, " "))
	}
	var rep struct {
		Install []struct {
			Metadata struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"metadata"`
		} `json:"install"`
	}
	_ = json.Unmarshal([]byte(out), &rep)
	var found []*pyPackage
	seen := map[string]bool{}
	for _, i := range rep.Install {
		p := newPyPackage(normalizePythonPackage(i.Metadata.Name)+"=="+i.Metadata.Version, false, python)
		if !seen[p.Name()] {
			seen[p.Name()] = true
			found = append(found, p)
		}
	}
	return found
}

func pkgIn(list []*pyPackage, p *pyPackage) bool {
	for _, q := range list {
		if q.Name() == p.Name() {
			return true
		}
	}
	return false
}

var resourceBlockRe = regexp.MustCompile(`(?ms)^  (resource "([^"]+)" do\n.*?^  end)\n`)

// resourceBlocksFromFormula is PyPI.resource_blocks_from_formula.
func resourceBlocksFromFormula(src string) map[string]string {
	out := map[string]string{}
	for _, m := range resourceBlockRe.FindAllStringSubmatch(src, -1) {
		out[m[2]] = m[1]
	}
	return out
}

// replaceResourceStanzas is FormulaAST#replace_resource_stanzas.
func replaceResourceStanzas(src, section string, replaceExisting, preserveLivecheck bool) (string, bool) {
	if !regexp.MustCompile(`\A\n* +`).MatchString(section) {
		section = regexp.MustCompile(`(?m)^(.)`).ReplaceAllString(section, "  $1")
	}
	if replaceExisting {
		testAt := regexp.MustCompile(`(?m)^  test do\n`).FindStringIndex(src)
		type rng struct{ start, end int }
		var nodes []rng
		for _, loc := range resourceBlockRe.FindAllStringSubmatchIndex(src, -1) {
			if testAt != nil && loc[0] > testAt[0] {
				continue
			}
			if preserveLivecheck && strings.Contains(src[loc[2]:loc[3]], "\n    livecheck do\n") {
				continue
			}
			nodes = append(nodes, rng{loc[0], loc[1]})
		}
		var groups [][]rng
		for _, n := range nodes {
			if len(groups) > 0 {
				last := groups[len(groups)-1]
				between := src[last[len(last)-1].end:n.start]
				contiguous := true
				for _, l := range strings.Split(between, "\n") {
					if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "# RESOURCE-ERROR:") {
						contiguous = false
					}
				}
				if contiguous {
					groups[len(groups)-1] = append(last, n)
					continue
				}
			}
			groups = append(groups, []rng{n})
		}
		if len(groups) > 1 {
			return src, false
		}
		if len(groups) == 1 {
			start, end := groups[0][0].start, groups[0][len(groups[0])-1].end
			// RESOURCE-ERROR comments directly above
			for {
				before := src[:start]
				m := regexp.MustCompile(`(?m)^ *# RESOURCE-ERROR:[^\n]*\n(?:[ \t]*\n)*\z`).FindStringIndex(before)
				if m == nil {
					break
				}
				start = m[0]
			}
			for end < len(src) && src[end] == '\n' {
				end++
			}
			return src[:start] + section + src[end:], true
		}
	}
	loc := regexp.MustCompile(`(?m)^  def install\b`).FindStringIndex(src)
	if loc == nil {
		ui.Odie("Could not find 'install' method!")
	}
	return src[:loc[0]] + section + src[loc[0]:], true
}

type pyOptions struct {
	version, packageName                        string
	packageNameSet                              bool
	extra, exclude                              []string
	installDeps, printOnly, quiet, verbose      bool
	ignoreErrors, ignoreNonPyPI, ignoreCooldown bool
}

// updatePythonResources is PyPI.update_python_resources!.
func updatePythonResources(f *homebrew.Formula, o pyOptions) bool {
	path := formulaFileForEdit(f, !o.printOnly)
	d := describeFormulaFile(f, path)
	var resources []fdResource
	if d.Stable != nil {
		resources = d.Stable.Resources
	}
	deps := []string(nil)
	if d.Pypi != nil && o.packageName == "" && !o.packageNameSet && len(o.extra) == 0 && len(o.exclude) == 0 {
		if d.Pypi.PackageName != nil {
			o.packageName, o.packageNameSet = *d.Pypi.PackageName, true
		}
		o.extra, o.exclude, deps = d.Pypi.ExtraPackages, d.Pypi.ExcludePackages, d.Pypi.Dependencies
	}
	var missing []string
	for _, dep := range deps {
		g := homebrew.LookupFormula(dep)
		if g == nil {
			ui.Odie("Formula %q not found but it is a dependency to update %q resources.", dep, f.Name)
		}
		if !homebrew.IsFormulaInstalled(g.Name) {
			missing = append(missing, dep)
		}
	}
	if len(missing) > 0 {
		msg := fmt.Sprintf("formulae required to update %q resources: %s", f.Name, strings.Join(missing, ", "))
		if !o.installDeps {
			ui.Odie("Missing %s", msg)
		}
		ui.Ohai("Installing %s", msg)
		for _, m := range missing {
			if runSelf("install", m) != 0 {
				ui.Exit(1)
			}
		}
	}
	// python_name: the newest python dependency (an installed one first)
	var pythons []*homebrew.Formula
	for _, dep := range append(append([]string{}, f.Dependencies...), f.BuildDependencies...) {
		if regexp.MustCompile(`^python(@.+)?$`).MatchString(homebrew.BaseName(dep)) {
			if g := homebrew.LookupFormula(dep); g != nil {
				pythons = append(pythons, g)
			}
		}
	}
	sort.SliceStable(pythons, func(i, j int) bool {
		return version.Compare(pythons[i].Versions.Stable, pythons[j].Versions.Stable) > 0
	})
	python := "python"
	if len(pythons) > 0 {
		python = pythons[0].Name
		for _, p := range pythons {
			if homebrew.IsFormulaInstalled(p.Name) {
				python = p.Name
				break
			}
		}
	}
	// main_package
	var main *pyPackage
	stableURL := ""
	if d.Stable != nil {
		stableURL = d.Stable.URL
	}
	vcs := d.Stable != nil && (d.Stable.Using == "git" || strings.HasSuffix(stableURL, ".git") || d.Stable.Specs["tag"] != "")
	switch {
	case o.packageName != "":
		ps := o.packageName
		if o.version == "" && d.Stable != nil && d.Stable.Version != "" {
			ps += "==" + d.Stable.Version
		}
		main = newPyPackage(ps, false, python)
		if stableURL != "" && ps != o.packageName && !strings.HasPrefix(stableURL, pythonhostedPrefix) && !vcs {
			if info, _ := main.pypiInfo(true); info == nil {
				main = newPyPackage(o.packageName+" @ "+stableURL, true, python)
			}
		}
	case o.packageNameSet:
		main = nil
	default:
		if stableURL == "" {
			ui.Odie("%s has no stable URL to determine the main Python package from.", homebrew.QualifiedFormulaName(f))
		}
		req := stableURL
		if vcs && d.Stable.Specs["tag"] != "" {
			req = "git+" + strings.TrimPrefix(stableURL, "git+") + "@" + d.Stable.Specs["tag"]
		} else if vcs && d.Stable.Specs["revision"] != "" {
			req = "git+" + strings.TrimPrefix(stableURL, "git+") + "@" + d.Stable.Specs["revision"]
		}
		main = newPyPackage(req, true, python)
	}
	if main == nil {
		if len(o.extra) == 0 {
			ui.Odie("The main package was skipped but no PyPI `extra_packages` were provided.")
		}
	} else if o.version != "" {
		if main.valid() {
			main.metadata()
			main.version = o.version
		} else if d.Pypi == nil || (d.Stable != nil && d.Stable.Version != o.version) {
			if o.ignoreNonPyPI {
				return false
			}
			ui.Odie("The main package is not a PyPI package, meaning that version-only updates cannot be performed. Please update its URL manually.")
		}
	}
	var extra, exclude []*pyPackage
	for _, p := range o.extra {
		extra = append(extra, newPyPackage(p, false, python))
	}
	for _, p := range o.exclude {
		exclude = append(exclude, newPyPackage(p, false, python))
	}
	for _, p := range []string{"argparse", "pip", "wsgiref"} {
		exclude = append(exclude, newPyPackage(p, false, python))
	}
	if len(pythons) > 0 && version.Compare(pythons[0].Versions.Stable, "3.12") < 0 {
		exclude = append(exclude, newPyPackage("setuptools", false, python))
	}
	var keepExcl []*pyPackage
	for _, p := range exclude {
		if !pkgIn(extra, p) {
			keepExcl = append(keepExcl, p)
		}
	}
	exclude = keepExcl
	var input []*pyPackage
	if main != nil {
		input = append(input, main)
	}
	for _, e := range extra {
		if !e.valid() && !o.ignoreNonPyPI {
			ui.Odie("%q is not available on PyPI.", e.String())
		}
		for _, ex := range input {
			if ex.Name() == e.Name() && ex.Version() != e.Version() {
				ui.Odie("Conflicting versions specified for the `%s` package: %s, %s", e.Name(), ex.Version(), e.Version())
			}
		}
		if !pkgIn(input, e) {
			input = append(input, e)
		}
	}
	testRes := map[string]bool{}
	nonPyPI := map[string]bool{}
	byName := map[string]fdResource{}
	for _, r := range resources {
		byName[r.Name] = r
		if r.Livecheck {
			continue
		}
		if r.Test {
			testRes[r.Name] = true
		} else if !strings.HasPrefix(r.URL, pythonhostedPrefix) {
			nonPyPI[r.Name] = true
		}
	}
	blocks := resourceBlocksFromFormula(string(d.Raw))
	if !homebrew.IsFormulaInstalled(python) {
		if runSelf("install", python) != 0 {
			ui.Exit(1)
		}
	}
	show := !o.printOnly && !o.quiet
	var names []string
	for _, p := range input {
		names = append(names, p.String())
	}
	if show {
		ui.Ohai("Retrieving PyPI dependencies for %q...", strings.Join(names, " "))
	}
	var exempt *pyPackage
	if o.ignoreCooldown {
		exempt = main
	}
	found := pipReport(input, python, o.verbose && show, exempt)
	var excl []*pyPackage
	for _, p := range exclude {
		if pkgIn(found, p) {
			excl = append(excl, p)
		}
	}
	exclude = excl
	if len(exclude) > 0 {
		var en []string
		for _, p := range exclude {
			en = append(en, p.String())
		}
		if show {
			ui.Ohai("Retrieving PyPI dependencies for excluded %q...", strings.Join(en, " "))
		}
		exclude = pipReport(exclude, python, o.verbose && show, nil)
	}
	excl = nil
	for _, p := range exclude {
		if !pkgIn(extra, p) {
			excl = append(excl, p)
		}
	}
	exclude = excl
	if main != nil && main.Name() != "" {
		exclude = append(exclude, newPyPackage(main.Name(), false, python))
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].Name() < found[j].Name() })
	var section, errs strings.Builder
	for _, p := range found {
		if pkgIn(exclude, p) {
			if show {
				ui.Ohai("Excluding %q", p.String())
			}
			var rest []*pyPackage
			for _, q := range exclude {
				if q.Name() != p.Name() {
					rest = append(rest, q)
				}
			}
			exclude = rest
			continue
		}
		if r, ok := byName[p.Name()]; ok && r.Livecheck {
			continue
		}
		if show {
			ui.Ohai("Getting PyPI info for %q", p.String())
		}
		info, perr := p.pypiInfo(o.ignoreErrors)
		if perr == "" {
			switch {
			case info == nil || info[0] == "":
				if o.ignoreErrors {
					perr = "unknown failure"
				} else {
					ui.Odie("Unable to resolve some dependencies. Please update the resources for %q manually.", f.Name)
				}
			case info[1] == "" || info[2] == "":
				if o.ignoreErrors {
					perr = "unable to find URL and/or sha256"
				} else {
					ui.Odie("Unable to find the URL and/or sha256 for the %q resource.\nPlease update the resources for %q manually.", info[0], f.Name)
				}
			default:
				name, url, sum, ver := info[0], info[1], info[2], info[3]
				wasNonPyPI := nonPyPI[name]
				delete(nonPyPI, name)
				if r, ok := byName[name]; ok {
					if b, ok := blocks[name]; ok && ((r.URL == url && r.Checksum == sum) || (wasNonPyPI && r.Version == ver)) {
						section.WriteString("  " + b + "\n\n")
						continue
					}
				}
				fmt.Fprintf(&section, "  resource %q do\n    url %q\n    sha256 %q\n  end\n\n", name, url, sum)
			}
		}
		if perr != "" {
			fmt.Fprintf(&errs, "  # RESOURCE-ERROR: Unable to resolve %q (%s)\n", p.String(), perr)
		}
	}
	var tests []string
	for n := range testRes {
		tests = append(tests, n)
	}
	sort.Strings(tests)
	for _, n := range tests {
		section.WriteString("  " + blocks[n] + "\n\n")
	}
	var parts []string
	if errs.Len() > 0 {
		parts = append(parts, errs.String())
	}
	parts = append(parts, section.String())
	resourceSection := strings.Join(parts, "\n")
	if len(exclude) > 0 {
		var en []string
		for _, p := range exclude {
			en = append(en, p.String())
		}
		ui.Odie("Excluded superfluous packages: %s", strings.Join(en, ", "))
	}
	if o.printOnly {
		fmt.Println(strings.TrimRight(resourceSection, "\n"))
		return true
	}
	if len(nonPyPI) > 0 {
		var ns []string
		for n := range nonPyPI {
			ns = append(ns, n)
		}
		sort.Strings(ns)
		ui.Odie("%q contains non-PyPI resources: %s\nPlease update the resources manually.", f.Name, strings.Join(ns, ", "))
	}
	if !o.quiet {
		ui.Ohai("Updating resource blocks")
	}
	replaceExisting := false
	for _, r := range resources {
		if !strings.HasPrefix(r.Name, "homebrew-") {
			replaceExisting = true
		}
	}
	out, ok := replaceResourceStanzas(string(d.Raw), resourceSection, replaceExisting, true)
	if !ok {
		ui.Odie("Unable to update resource blocks for %q automatically. Please update them manually.", f.Name)
	}
	if err := writeKeepingMode(path, []byte(out)); err != nil {
		ui.Odie("%v", err)
	}
	if errs.Len() > 0 {
		ui.Onoe("Unable to resolve some dependencies. Please check %s for RESOURCE-ERROR comments.", path)
		ui.SetFailed()
	}
	return true
}

func cmdUpdatePythonResources(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if o.Has("silent") {
		ui.Odie("Calling `brew update-python-resources --silent` is disabled! Use `--quiet` instead.")
	}
	if len(o.Pos) == 0 {
		ui.Odie("Invalid usage: This command requires at least 1 formula argument.")
	}
	split := func(k string) []string {
		v, ok := o.Val(k)
		if !ok || v == "" {
			return nil
		}
		return strings.Split(v, ",")
	}
	for _, n := range o.Pos {
		f := resolvePackage(n, o.withFlag("formula", "")).f
		official := homebrew.OfficialTap(f.Tap) || f.Tap == ""
		po := pyOptions{printOnly: o.Has("print-only"), quiet: ui.Quiet, verbose: ui.Verbose, installDeps: o.Has("install-dependencies"),
			ignoreNonPyPI: o.Has("ignore-non-pypi-packages"), extra: split("extra-packages"), exclude: split("exclude-packages")}
		po.version, _ = o.Val("version")
		po.packageName, po.packageNameSet = o.Val("package-name")
		if !official {
			po.ignoreErrors, po.ignoreCooldown = o.Has("ignore-errors"), o.Has("ignore-main-package-cooldown")
		}
		updatePythonResources(f, po)
	}
	ui.ExitIfFailed()
}

func cmdFormulaPythonResources(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	tapFlag, hasTap := o.Val("tap")
	var formulae []*homebrew.Formula
	if o.Has("all") {
		if len(o.Pos) > 0 {
			ui.Odie("Invalid usage: `--all` cannot be combined with named formulae.")
		}
		homebrew.EnsureAPI()
		for _, n := range homebrew.FormulaAPI.Names() {
			if f := homebrew.LookupFormula(n); f != nil {
				formulae = append(formulae, f)
			}
		}
	} else {
		if len(o.Pos) == 0 {
			ui.Odie("Invalid usage: This command requires at least 1 formula argument.")
		}
		if hasTap {
			ui.Odie("Invalid usage: `--tap` requires `--all`.")
		}
		for _, n := range o.Pos {
			formulae = append(formulae, resolvePackage(n, o.withFlag("formula", "")).f)
		}
	}
	var out []om
	for _, f := range formulae {
		tap := f.Tap
		if tap == "" {
			tap = "homebrew/core"
		}
		if hasTap && tap != strings.ToLower(tapFlag) {
			continue
		}
		path, err := formulaSource(f)
		if err != nil {
			continue
		}
		d := describeFormulaFile(f, path)
		var res []om
		if d.Stable != nil {
			for _, r := range d.Stable.Resources {
				if regexp.MustCompile(`\Ahttps?://files\.pythonhosted\.org/`).MatchString(r.URL) {
					res = append(res, om{{"name", r.Name}, {"url", r.URL}})
				}
			}
		}
		if len(res) == 0 {
			continue
		}
		sort.SliceStable(res, func(i, j int) bool { return res[i][0].v.(string) < res[j][0].v.(string) })
		out = append(out, om{{"name", f.Name}, {"tap", tap}, {"deprecated", f.Deprecated}, {"disabled", f.Disabled}, {"resources", res}})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i][0].v.(string) < out[j][0].v.(string) })
	b, _ := json.Marshal(out)
	if out == nil {
		b = []byte("[]")
	}
	var pretty bytes.Buffer
	_ = json.Indent(&pretty, b, "", "  ")
	fmt.Println(pretty.String())
}
