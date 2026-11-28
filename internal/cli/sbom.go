package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
)

// The SPDX SBOM Homebrew writes into a keg built from source
// (SBOM.create(formula, tab).write, sbom.rb).

// om is a JSON object that keeps its keys' order.
type om []kv

type kv struct {
	k string
	v any
}

func (o om) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, e := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(e.k)
		b.Write(k)
		b.WriteByte(':')
		v, err := marshalNoEscape(e.v)
		if err != nil {
			return nil, err
		}
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func marshalNoEscape(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

func noAssertion(s string) string {
	if strings.TrimSpace(s) == "" {
		return "NOASSERTION"
	}
	return s
}

// spdxID is SBOM.spdx_id.
func spdxID(id string) string {
	var b strings.Builder
	for _, c := range []byte(id) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, ".%02x.", c)
		}
	}
	return "SPDXRef-" + b.String()
}

// purlEncode is Homebrew::Vulns::Purl.encode.
func purlEncode(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("-._~:", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// purl is Homebrew::Vulns::Purl#to_s (with its per-type normalisation).
func purl(typ, namespace, name, version string) string {
	switch typ {
	case "pypi":
		name = strings.ReplaceAll(strings.ToLower(name), "_", "-")
	case "hex":
		namespace, name = strings.ToLower(namespace), strings.ToLower(name)
	case "cpan":
		namespace = strings.ToUpper(namespace)
	}
	s := "pkg:" + typ + "/"
	if namespace != "" {
		var parts []string
		for _, p := range strings.Split(namespace, "/") {
			if p != "" {
				parts = append(parts, purlEncode(p))
			}
		}
		s += strings.Join(parts, "/") + "/"
	}
	s += purlEncode(name)
	if version != "" {
		s += "@" + purlEncode(version)
	}
	return s
}

// brewPurl is SBOM.brew_purl.
func brewPurl(fullName, version string) string {
	ns, name := "", fullName
	if i := strings.LastIndexByte(fullName, '/'); i >= 0 {
		ns, name = fullName[:i], fullName[i+1:]
	}
	return purl("brew", ns, name, version)
}

var (
	archiveExt   = regexp.MustCompile(`(?i)\.(?:tar\.gz|tar\.bz2|tar\.xz|tgz|zip|gem|crate|tar|nupkg)$`)
	pypiURL      = regexp.MustCompile(`^https://(?:files\.pythonhosted|pypi\.python)\.org/packages/(?:[^/]+/){3}[^/]+$`)
	npmURL       = regexp.MustCompile(`^https://registry\.npmjs\.org/(?:((?:@|%40)[^/]+)/)?([^/@%][^/]*)/-/`)
	cratesURL    = regexp.MustCompile(`^https://static\.crates\.io/crates/([^/]+)/`)
	gemURL       = regexp.MustCompile(`^https://rubygems\.org/(?:downloads|gems)/`)
	hackageURL   = regexp.MustCompile(`^https://hackage\.haskell\.org/package/([^/]+)`)
	hackagePkgID = regexp.MustCompile(`^(.+)-(\d+(?:\.\d+)*)$`)
	hexURL       = regexp.MustCompile(`^https://repo\.hex\.pm/tarballs/`)
	cpanURL      = regexp.MustCompile(`/authors/id/[A-Z]/[A-Z]{2}/([A-Z][A-Z0-9-]+)/`)
	cpanDist     = regexp.MustCompile(`^(.+)-(v?\d[\d._]*)(?:-TRIAL\d*)?$`)
	mavenURL     = regexp.MustCompile(`^https://repo1?\.maven\.(?:apache\.)?org/maven2/(.+)/([^/]+)/([^/]+)/([^/]+)$`)
	mavenSearch  = regexp.MustCompile(`^https://search\.maven\.org/remotecontent\?filepath=(.+)/([^/]+)/([^/]+)/([^/]+)$`)
	cranURL      = regexp.MustCompile(`^https://(?:cran|cloud)\.r-project\.org/src/contrib/(?:Archive/[^/]+/)?([^/_]+)_([^/]+)\.tar\.gz$`)
	nugetURL     = regexp.MustCompile(`^https://(?:api|www)\.nuget\.org/(?:v3-flatcontainer|api/v2/package)/([^/]+)/([^/]+)(?:/|$)`)
	gemPlatform  = regexp.MustCompile(`-(?:java|jruby|truffleruby|dalvik|dotnet|mswin\d+(?:_\d+)?|\w+-(?:aix|cygwin|darwin|freebsd|linux|macruby|mingw\w*|mswin\d*|netbsd\w*|openbsd|bitrig|solaris|wasi)(?:[-_][\w.]+)?)$`)
	gemVersion   = regexp.MustCompile(`^\d[\w.]*$`)
)

func pctDecode(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	return regexp.MustCompile(`%[0-9A-Fa-f]{2}`).ReplaceAllStringFunc(s, func(m string) string {
		var c byte
		fmt.Sscanf(m[1:], "%02x", &c)
		return string([]byte{c})
	})
}

// registryPurl is Homebrew::Vulns::Identify.registry_package(url).purl.
func registryPurl(url string) string {
	if i := strings.IndexByte(url, '#'); i >= 0 {
		url = url[:i]
	}
	base := archiveExt.ReplaceAllString(pctDecode(filepath.Base(url)), "")
	afterPrefix := func(name string) string {
		if v, ok := strings.CutPrefix(base, name+"-"); ok && v != "" {
			return v
		}
		return ""
	}
	switch {
	case pypiURL.MatchString(url) && !strings.HasSuffix(url, ".whl"):
		i := strings.LastIndexByte(base, '-')
		if i <= 0 {
			return ""
		}
		return purl("pypi", "", base[:i], base[i+1:])
	case npmURL.MatchString(url):
		m := npmURL.FindStringSubmatch(url)
		ns := ""
		if m[1] != "" {
			ns = "@" + strings.TrimPrefix(pctDecode(m[1]), "@")
		}
		name := pctDecode(m[2])
		if v := afterPrefix(name); v != "" {
			return purl("npm", ns, name, v)
		}
	case cratesURL.MatchString(url):
		name := pctDecode(cratesURL.FindStringSubmatch(url)[1])
		if v := afterPrefix(name); v != "" {
			return purl("cargo", "", name, v)
		}
	case gemURL.MatchString(url):
		d := gemPlatform.ReplaceAllString(base, "")
		if i := strings.LastIndexByte(d, '-'); i > 0 && gemVersion.MatchString(d[i+1:]) {
			return purl("gem", "", d[:i], d[i+1:])
		}
	case hackageURL.MatchString(url):
		if m := hackagePkgID.FindStringSubmatch(hackageURL.FindStringSubmatch(url)[1]); m != nil {
			return purl("hackage", "", m[1], m[2])
		}
	case hexURL.MatchString(url):
		if name, v, ok := strings.Cut(base, "-"); ok {
			return purl("hex", "", name, v)
		}
	case cpanURL.MatchString(url):
		if m := cpanDist.FindStringSubmatch(base); m != nil {
			return purl("cpan", cpanURL.FindStringSubmatch(url)[1], m[1], m[2])
		}
	case mavenURL.MatchString(url), mavenSearch.MatchString(url):
		m := mavenURL.FindStringSubmatch(url)
		if m == nil {
			m = mavenSearch.FindStringSubmatch(url)
		}
		if strings.HasPrefix(m[4], m[2]+"-"+m[3]+".") || strings.HasPrefix(m[4], m[2]+"-"+m[3]+"-") {
			return purl("maven", strings.ReplaceAll(m[1], "/", "."), m[2], m[3])
		}
	case cranURL.MatchString(url):
		m := cranURL.FindStringSubmatch(url)
		return purl("cran", "", m[1], m[2])
	case nugetURL.MatchString(url):
		m := nugetURL.FindStringSubmatch(url)
		return purl("nuget", "", m[1], m[2])
	}
	return ""
}

// bottleInfo is SBOM#get_bottle_info: this machine's bottle (or "all").
func bottleInfo(f *homebrew.Formula) map[string]string {
	if f == nil {
		return nil
	}
	files := f.Bottle.Stable.Files
	b, ok := files[homebrew.PlatformTag()]
	if !ok {
		b, ok = files["all"]
	}
	if !ok {
		return nil
	}
	return map[string]string{"url": b.URL, "sha256": b.SHA256, "cellar": b.Cellar}
}

// writeSourceSBOM writes keg/sbom.spdx.json for a source build, from its
// receipt and the formula's source (the policy phase's view of it).
func writeSourceSBOM(f *homebrew.Formula, keg string, pol brewfile.FormulaRunResult) error {
	return writeSBOM(f, keg, pol, false)
}

// writeSBOM is SBOM.create(formula, tab).write(bottling:): a bottle's SBOM
// (bottling) leaves out the compiler, the runtime dependencies' bottles and
// the bottle itself, which depend on the machine that pours it.
func writeSBOM(f *homebrew.Formula, keg string, pol brewfile.FormulaRunResult, bottling bool) error {
	raw, err := sbomDocument(f, keg, pol, bottling).MarshalJSON()
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(keg, "sbom.spdx.json"), out.Bytes(), 0o644)
}

// sbomSupplement is SBOM#to_spdx_supplement: the machine-specific parts a
// bottle's SBOM leaves out (runtime dependencies' bottles, the compiler).
func sbomSupplement(f *homebrew.Formula, keg string, pol brewfile.FormulaRunResult) map[string]any {
	raw, _ := sbomDocument(f, keg, pol, false).MarshalJSON()
	var doc struct {
		Packages []map[string]any `json:"packages"`
	}
	_ = json.Unmarshal(raw, &doc)
	bottleID, archiveID := spdxID("Bottle-"+f.Name), spdxID("Archive-"+f.Name+"-src")
	packages, describes, rels := []any{}, []any{}, []any{}
	var compiler, stdlib any
	for _, p := range doc.Packages {
		id, _ := p["SPDXID"].(string)
		switch {
		case strings.HasPrefix(id, "SPDXRef-Package-"):
			packages = append(packages, p)
			describes = append(describes, id)
			rels = append(rels, map[string]any{"spdxElementId": id, "relationshipType": "RUNTIME_DEPENDENCY_OF", "relatedSpdxElement": bottleID})
		case id == "SPDXRef-Compiler":
			compiler = p
		case id == "SPDXRef-Stdlib":
			stdlib = p
		}
	}
	for _, p := range []any{compiler, stdlib} {
		if p != nil {
			packages = append(packages, p)
			describes = append(describes, p.(map[string]any)["SPDXID"])
		}
	}
	if compiler != nil {
		rels = append(rels, map[string]any{"spdxElementId": "SPDXRef-Compiler", "relationshipType": "BUILD_TOOL_OF", "relatedSpdxElement": archiveID})
	}
	if stdlib != nil {
		rels = append(rels, map[string]any{"spdxElementId": "SPDXRef-Stdlib", "relationshipType": "DEPENDENCY_OF", "relatedSpdxElement": bottleID})
	}
	return map[string]any{"documentDescribes": describes, "packages": packages, "relationships": rels}
}

func sbomDocument(f *homebrew.Formula, keg string, pol brewfile.FormulaRunResult, bottling bool) om {
	var tab struct {
		SourceModifiedTime  int64            `json:"source_modified_time"`
		Compiler            string           `json:"compiler"`
		Stdlib              string           `json:"stdlib"`
		BuiltOn             map[string]any   `json:"built_on"`
		RuntimeDependencies []map[string]any `json:"runtime_dependencies"`
	}
	if b, err := os.ReadFile(filepath.Join(keg, "INSTALL_RECEIPT.json")); err == nil {
		_ = json.Unmarshal(b, &tab)
	}
	name := f.Name
	version := pol.SourceVersion
	modified := time.Unix(tab.SourceModifiedTime, 0).UTC().Format("2006-01-02T15:04:05Z")
	tapName := f.Tap
	if tapName == "" {
		tapName = "homebrew/core"
	}
	full := tapName + "/" + name
	archiveID, fileID := spdxID("Archive-"+name+"-src"), spdxID("File-"+name)
	bottle := bottleInfo(f)
	bottlePackage := !bottling && bottle != nil && pol.Spec == "stable" && version != ""
	described := archiveID
	if bottlePackage {
		described = spdxID("Bottle-" + name)
	}
	sha := func(v string) []any {
		if v == "" {
			return []any{}
		}
		return []any{om{{"algorithm", "SHA256"}, {"checksumValue", v}}}
	}
	// runtime dependencies with this machine's bottles (full_spdx_runtime_dependencies)
	var runtime []any
	var runtimeRel []any
	for _, d := range tab.RuntimeDependencies {
		if bottling {
			break
		}
		fullName, _ := d["full_name"].(string)
		pkgVersion, _ := d["pkg_version"].(string)
		df := homebrew.LookupFormula(fullName)
		bi := bottleInfo(df)
		if df == nil || bi == nil {
			continue
		}
		url := ""
		if pkgVersion == df.PkgVersion() {
			url = bi["url"]
		}
		id := spdxID("Package-SPDXRef-" + df.Name + "-" + pkgVersion)
		runtime = append(runtime, om{
			{"SPDXID", id}, {"name", df.Name}, {"versionInfo", pkgVersion}, {"filesAnalyzed", false},
			{"licenseDeclared", "NOASSERTION"}, {"licenseConcluded", noAssertion(df.License)},
			{"downloadLocation", noAssertion(url)}, {"copyrightText", "NOASSERTION"},
			{"checksums", []any{om{{"algorithm", "SHA256"}, {"checksumValue", noAssertion(bi["sha256"])}}}},
			{"externalRefs", []any{om{{"referenceCategory", "PACKAGE-MANAGER"}, {"referenceLocator", brewPurl(fullName, pkgVersion)}, {"referenceType", "purl"}}}},
		})
		runtimeRel = append(runtimeRel, om{{"spdxElementId", id}, {"relationshipType", "RUNTIME_DEPENDENCY_OF"}, {"relatedSpdxElement", described}})
	}
	var patches, patchRel []any
	for _, p := range pol.Patches {
		id := spdxID(fmt.Sprintf("Patch-%s-%d", name, p.Index))
		patches = append(patches, om{
			{"SPDXID", id}, {"name", fmt.Sprintf("%s patch %d", name, p.Index)}, {"filesAnalyzed", false},
			{"licenseDeclared", "NOASSERTION"}, {"licenseConcluded", "NOASSERTION"}, {"downloadLocation", noAssertion(p.URL)},
			{"copyrightText", "NOASSERTION"}, {"checksums", sha(p.Checksum)}, {"externalRefs", []any{}},
		})
		patchRel = append(patchRel, om{{"spdxElementId", id}, {"relationshipType", "PATCH_APPLIED"}, {"relatedSpdxElement", archiveID}})
	}
	refs := []any{om{{"referenceCategory", "PACKAGE-MANAGER"}, {"referenceLocator", brewPurl(full, version)}, {"referenceType", "purl"}}}
	if r := registryPurl(pol.SourceURL); r != "" {
		refs = append(refs, om{{"referenceCategory", "PACKAGE-MANAGER"}, {"referenceLocator", r}, {"referenceType", "purl"}})
	}
	compiler := tab.Compiler
	if compiler == "" {
		compiler = map[bool]string{true: "clang", false: "gcc"}[strings.Contains(homebrew.PlatformTag(), "linux") == false]
	}
	xcode, _ := tab.BuiltOn["xcode"].(string)
	packages := []any{om{
		{"SPDXID", archiveID}, {"name", name}, {"versionInfo", version}, {"filesAnalyzed", false},
		{"licenseDeclared", "NOASSERTION"}, {"builtDate", modified}, {"licenseConcluded", noAssertion(f.License)},
		{"downloadLocation", pol.SourceURL}, {"copyrightText", "NOASSERTION"}, {"externalRefs", refs},
		{"checksums", sha(pol.SourceChecksum)},
	}}
	packages = append(packages, patches...)
	packages = append(packages, runtime...)
	compilerInfo := !bottling
	if compilerInfo {
		packages = append(packages, om{
			{"SPDXID", "SPDXRef-Compiler"}, {"name", compiler}, {"versionInfo", noAssertion(xcode)}, {"filesAnalyzed", false},
			{"licenseDeclared", "NOASSERTION"}, {"licenseConcluded", "NOASSERTION"}, {"copyrightText", "NOASSERTION"},
			{"downloadLocation", "NOASSERTION"}, {"checksums", []any{}}, {"externalRefs", []any{}},
		})
	}
	if compilerInfo && tab.Stdlib != "" {
		packages = append(packages, om{
			{"SPDXID", "SPDXRef-Stdlib"}, {"name", tab.Stdlib}, {"versionInfo", tab.Stdlib}, {"filesAnalyzed", false},
			{"licenseDeclared", "NOASSERTION"}, {"licenseConcluded", "NOASSERTION"}, {"copyrightText", "NOASSERTION"},
			{"downloadLocation", "NOASSERTION"}, {"checksums", []any{}}, {"externalRefs", []any{}},
		})
	}
	if bottlePackage {
		packages = append(packages, om{
			{"SPDXID", spdxID("Bottle-" + name)}, {"name", name}, {"versionInfo", version}, {"filesAnalyzed", false},
			{"licenseDeclared", "NOASSERTION"}, {"builtDate", modified}, {"licenseConcluded", noAssertion(f.License)},
			{"downloadLocation", bottle["url"]}, {"copyrightText", "NOASSERTION"},
			{"externalRefs", []any{om{{"referenceCategory", "PACKAGE-MANAGER"}, {"referenceLocator", brewPurl(full, version)}, {"referenceType", "purl"}}}},
			{"checksums", []any{om{{"algorithm", "SHA256"}, {"checksumValue", bottle["sha256"]}}}},
		})
	}
	files := []any{}
	if pol.SourceChecksum != "" {
		fileName := pol.SourceURL[strings.LastIndexByte(pol.SourceURL, '/')+1:]
		if fileName == "" {
			fileName = name + "-" + version
		}
		files = append(files, om{{"SPDXID", fileID}, {"fileName", fileName}, {"checksums", sha(pol.SourceChecksum)}})
	}
	var base []any
	if pol.SourceChecksum != "" {
		base = append(base, om{{"spdxElementId", fileID}, {"relationshipType", "PACKAGE_OF"}, {"relatedSpdxElement", archiveID}})
	}
	if compilerInfo {
		base = append(base, om{{"spdxElementId", "SPDXRef-Compiler"}, {"relationshipType", "BUILD_TOOL_OF"}, {"relatedSpdxElement", archiveID}})
	}
	if compilerInfo && tab.Stdlib != "" {
		base = append(base, om{{"spdxElementId", "SPDXRef-Stdlib"}, {"relationshipType", "DEPENDENCY_OF"}, {"relatedSpdxElement", described}})
	}
	var describes []any
	for _, p := range packages {
		describes = append(describes, p.(om)[0].v)
	}
	rels := append(append(append([]any{}, runtimeRel...), patchRel...), base...)
	doc := om{
		{"SPDXID", "SPDXRef-DOCUMENT"}, {"spdxVersion", "SPDX-2.3"}, {"name", "SBOM-SPDX-" + name + "-" + version},
		{"creationInfo", om{{"created", modified}, {"creators", []any{"Tool: https://github.com/Homebrew/brew"}}}},
		{"dataLicense", "CC0-1.0"}, {"documentNamespace", "https://formulae.brew.sh/spdx/" + name + "-" + version + ".json"},
		{"documentDescribes", describes}, {"files", files}, {"packages", packages}, {"relationships", rels},
	}
	return doc
}
