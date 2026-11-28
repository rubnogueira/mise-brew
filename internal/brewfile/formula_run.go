package brewfile

import (
	_ "embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// A formula's install, post_install and test code is run by the same
// interpreter, with formula_build.rb loaded after formula_prelude.rb: real
// paths instead of the API placeholders, Pathname/FileUtils/File writing
// through __mb_fs, Formula#system through __mb_run, and Homebrew's staging,
// patching, InstallSteps runner and test assertions.

//go:embed formula_build.rb
var formulaBuild string

//go:embed trap_fetchcontent_provider.cmake
var trapFetchContent string

const buildPreludeFirstLine = 300001

// inspectFormulaRun, set by tests, gets the loaded formula instead of a phase
// being run.
var inspectFormulaRun func(in *rbInterp, f rbValue)

var (
	buildPreludeOnce sync.Once
	buildPreludeBody []node
	buildPreludeErr  error
)

// FormulaRun says which part of a formula to run and how.
type FormulaRun struct {
	Phase   string // "install", "post_install", "test", "fetch" or "interactive"
	Head    bool   // build the head spec (--HEAD)
	Version string // the installed keg's version, for post_install and test ("" for install)
	// Env is the environment commands run with (superenv's); nil keeps
	// this process's.
	Env     []string
	Verbose bool
	KeepTmp bool
	Git     bool   // --interactive --git: the source becomes a Git repository
	Temp    string // HOMEBREW_TEMP; default the system's
	LogDir  string // where each command's output is kept
	TapPath string // the tap's directory, for local patches ("" : next to Path)
	// Staging is where the source is unpacked for a fetch phase and the
	// offline build after it ("" : a temporary directory of the build's).
	Staging string
	// --build-bottle (with --bottle-arch) and --debug-symbols
	BuildBottle, DebugSymbols bool
	BottleArch                string
	// LibraryPath stands in for HOMEBREW_LIBRARY_PATH (std_cmake_args'
	// cmake/trap_fetchcontent_provider.cmake is written there).
	LibraryPath    string
	ShimsPath      string // superenv's compiler shims (Superenv.shims_path)
	Stdout, Stderr io.Writer
	// Fetch returns the cached download of a resource, or a checkout
	// directory for version-control URLs.
	Fetch func(FetchRequest) (string, error)
	// Extract unpacks a download into dir; a file that is not an archive
	// is copied there as basename.
	Extract func(file, dir, basename string) error
	// Lookup is another formula's description in the JSON shape of
	// Homebrew's formula API ("" if unknown), for Formula["name"],
	// Keg#to_formula and dependency walks; FormulaNames are the core tap's.
	Lookup       func(name string) string
	FormulaNames func() []string
	// TapFile makes a file of the formula's tap (a path relative to
	// TapPath) available on disk, for local patches and required files.
	TapFile func(rel string) (string, error)
	// LivecheckSource is the Ruby source of a formula or cask a livecheck
	// block references (`formula "x"`, `cask "y"`): its source, path,
	// tap and fully-qualified name.
	LivecheckSource func(kind, name string) (src, path, tap, full string, err error)
}

// FetchRequest is one download a formula's code needs.
type FetchRequest struct {
	Name, URL, Using, SHA256 string
	Specs                    map[string]string // tag, branch, revision, ...
	Mirrors                  []string
}

// FormulaRunResult is what an install produced.
type FormulaRunResult struct {
	Version string // the keg's version (HEAD-abc1234 for --HEAD)
	Prefix  string // the keg
	// Build facts for the install receipt.
	SourceModifiedTime int64
	Paths              []string // what the fetch phase downloaded
	// the policy phase's: network access per phase (build, test,
	// postinstall) and whether the formula defines `fetch`
	Network      map[string]bool
	FetchDefined bool
	// the active spec's source and external patches, for the SBOM
	SourceURL, SourceChecksum, SourceVersion, Spec string
	Patches                                        []PatchInfo
	CompilerFailures                               []CompilerFailure
}

// CompilerFailure is a formula's fails_with.
type CompilerFailure struct {
	Type, Version   string
	ExactMajorMatch bool
}

// PatchInfo is an external patch (its index among the spec's patches).
type PatchInfo struct {
	Index         int
	URL, Checksum string
}

// RunFormula runs one phase of a formula's code against the real
// filesystem. o's Prefix, Cellar and Repository must be real paths.
// newFormulaInterp prepares an interpreter for formula code: the
// defaults RunFormula fills in, the constants formula_build.rb reads and,
// from r, the environment commands run with.
func newFormulaInterp(src []byte, o *FormulaOptions, r *FormulaRun) (*rbInterp, error) {
	preludeOnce.Do(func() { preludeBody, preludeErr = parseRuby(formulaPrelude, preludeFirstLine) })
	if preludeErr != nil {
		return nil, fmt.Errorf("formula prelude: %w", preludeErr)
	}
	buildPreludeOnce.Do(func() { buildPreludeBody, buildPreludeErr = parseRuby(formulaBuild, buildPreludeFirstLine) })
	if buildPreludeErr != nil {
		return nil, fmt.Errorf("formula build prelude: %w", buildPreludeErr)
	}
	if o.Prefix == "" || strings.HasPrefix(o.Prefix, "$") {
		return nil, fmt.Errorf("%s: running formula code needs a real prefix", o.Name)
	}
	if o.FullName == "" {
		o.FullName = o.Name
	}
	if o.Repository == "" {
		o.Repository = o.Prefix
	}
	if o.Cache == "" {
		o.Cache = os.TempDir()
	}
	if o.BottleRoot == "" {
		o.BottleRoot = "https://ghcr.io/v2/homebrew/core"
	}
	if r.Stdout == nil {
		r.Stdout = os.Stdout
	}
	if r.Stderr == nil {
		r.Stderr = os.Stderr
	}
	if r.Temp == "" {
		r.Temp = os.TempDir()
	}
	if r.LibraryPath != "" {
		p := filepath.Join(r.LibraryPath, "cmake", "trap_fetchcontent_provider.cmake")
		if b, err := os.ReadFile(p); err != nil || string(b) != trapFetchContent {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(p, []byte(trapFetchContent), 0o644); err != nil {
				return nil, err
			}
		}
	}
	plat := hostPlatform()
	in := newInterp(o.Path, o.Path)
	in.run = r
	// what the subset can't evaluate while the formula file is read (DSL
	// it ignores) only matters with MISEBREW_FORMULA_DEBUG
	in.stdout, in.stderr = r.Stdout, discard{}
	if os.Getenv("MISEBREW_FORMULA_DEBUG") != "" {
		in.stderr = r.Stderr
	}
	in.formulaVersion = o.FormulaVersion
	if in.formulaVersion == nil {
		in.formulaVersion = func(string) string { return "" }
	}
	if r.Env != nil {
		// commands see exactly r.Env; ENV changes made by the formula go on top
		keep := map[string]bool{}
		for _, kv := range r.Env {
			k, v, _ := strings.Cut(kv, "=")
			keep[k] = true
			in.env[k] = &v
		}
		for _, kv := range os.Environ() {
			if k, _, _ := strings.Cut(kv, "="); !keep[k] {
				in.env[k] = nil
			}
		}
	}
	_, data, _ := strings.Cut(string(src), "\n__END__\n")
	defaultPrefix := "/home/linuxbrew/.linuxbrew"
	if plat.OS == "macos" {
		defaultPrefix = map[bool]string{true: "/opt/homebrew", false: "/usr/local"}[plat.Arch == "arm64"]
	}
	for k, v := range map[string]string{
		"MISEBREW_FORMULA_NAME": o.Name, "MISEBREW_FORMULA_FULL_NAME": o.FullName, "MISEBREW_FORMULA_TAP": o.Tap,
		"MISEBREW_PREFIX": o.Prefix, "MISEBREW_CELLAR": o.Cellar, "MISEBREW_REPOSITORY": o.Repository,
		"MISEBREW_CACHE": o.Cache, "MISEBREW_BOTTLE_ROOT": o.BottleRoot, "MISEBREW_TODAY": o.Today,
		"MISEBREW_OS": plat.OS, "MISEBREW_ARCH": plat.Arch, "MISEBREW_MACOS_VERSION": plat.MacOSVersion,
		"MISEBREW_DEFAULT_PREFIX": defaultPrefix,
		"MISEBREW_HOST_OS":        plat.OS, "MISEBREW_HOST_ARCH": plat.Arch,
		"MISEBREW_HOST_MACOS_VERSION": plat.MacOSVersion,
		"MISEBREW_CASK_FULL_TOKEN":    o.FullName, "MISEBREW_CASK_TAP": o.Tap, "MISEBREW_CASK_LANGUAGE": o.Language,
		"MISEBREW_PHASE": r.Phase, "MISEBREW_KEG_VERSION": r.Version, "MISEBREW_TEMP": r.Temp,
		"MISEBREW_LOGS": r.LogDir, "MISEBREW_DATA": data, "MISEBREW_TAP_PATH": r.TapPath, "MISEBREW_STAGING": r.Staging,
		"MISEBREW_FORMULA_PATH": o.Path, "MISEBREW_LIBRARY_PATH": r.LibraryPath, "MISEBREW_SHIMS_PATH": r.ShimsPath,
	} {
		in.consts[k] = v
	}
	if o.Today == "" {
		in.consts["MISEBREW_TODAY"] = todayUTC()
	}
	in.consts["MISEBREW_API_MODE"] = false
	in.consts["MISEBREW_HEAD"] = r.Head
	in.consts["MISEBREW_VERBOSE"] = r.Verbose
	in.consts["MISEBREW_KEEP_TMP"] = r.KeepTmp
	in.consts["MISEBREW_GIT"] = r.Git
	in.consts["MISEBREW_BUILD_BOTTLE"] = r.BuildBottle
	in.consts["MISEBREW_DEBUG_SYMBOLS"] = r.DebugSymbols
	in.consts["MISEBREW_BOTTLE_ARCH"] = r.BottleArch
	return in, nil
}

func RunFormula(src []byte, o FormulaOptions, r FormulaRun) (res FormulaRunResult, err error) {
	in, err := newFormulaInterp(src, &o, &r)
	if err != nil {
		return res, err
	}
	defer func() {
		if rec := recover(); rec != nil {
			switch e := rec.(type) {
			case *rbError:
				err = &FormulaError{Class: e.class, Msg: e.msg, Where: where(o.Path, e.line)}
			case *rbParseGap:
				err = &UnsupportedSyntaxError{File: e.file, Line: e.err.line, Msg: e.err.msg}
			case *rbUnknown:
				err = fmt.Errorf("%s: can't evaluate %s", o.Name, e.what)
			default:
				err = fmt.Errorf("%s: internal error: %v", o.Name, rec)
			}
		}
	}()
	defer in.stopThreads() // after reapProcs
	defer in.reapProcs()
	sc := newScope(nil, &frame{name: "<main>"})
	in.evalBody(preludeBody, sc)
	in.evalBody(buildPreludeBody, sc)
	in.evalSource(string(src), o.Path, sc)
	base, _ := in.consts["Formula"].(*rbUserClass)
	klass := in.formulaClass(base, o.Name)
	if klass == nil {
		return res, fmt.Errorf("%s: no Formula subclass found", o.Name)
	}
	f := in.callClass(klass, "new", nil, nil, 0)
	if inspectFormulaRun != nil {
		inspectFormulaRun(in, f)
		return res, nil
	}
	in.strictGaps = true
	in.stderr = r.Stderr
	defer func() { // Kernel#at_exit blocks, last registered first
		for i := len(in.atExit) - 1; i >= 0; i-- {
			func() {
				defer func() { _ = recover() }()
				in.callProc(in.atExit[i], nil, nil)
			}()
		}
	}()
	out, _ := in.call(f, "misebrew_run", []rbValue{r.Phase}, nil, 0).(*rbHash)
	if out != nil {
		if v, ok := out.get("version"); ok {
			res.Version = in.toS(v)
		}
		if v, ok := out.get("prefix"); ok {
			res.Prefix = in.toS(v)
		}
		if v, ok := out.get("paths"); ok {
			for _, p := range toArray(v) {
				res.Paths = append(res.Paths, in.toS(p))
			}
		}
		if v, ok := out.get("network"); ok {
			if h, ok := v.(*rbHash); ok {
				res.Network = map[string]bool{}
				for i, k := range h.keys {
					res.Network[in.toS(k)] = truthy(h.vals[i])
				}
			}
		}
		if v, ok := out.get("source"); ok {
			if h, ok := v.(*rbHash); ok {
				get := func(k string) string {
					if x, ok := h.get(k); ok && x != nil {
						return in.toS(x)
					}
					return ""
				}
				res.SourceURL, res.SourceChecksum, res.SourceVersion, res.Spec = get("url"), get("checksum"), get("version"), get("spec")
			}
		}
		if v, ok := out.get("patches"); ok {
			for _, p := range toArray(v) {
				if h, ok := p.(*rbHash); ok {
					pi := PatchInfo{}
					if x, ok := h.get("index"); ok {
						if n, ok := x.(int64); ok {
							pi.Index = int(n)
						}
					}
					if x, ok := h.get("url"); ok {
						pi.URL = in.toS(x)
					}
					if x, ok := h.get("checksum"); ok && x != nil {
						pi.Checksum = in.toS(x)
					}
					res.Patches = append(res.Patches, pi)
				}
			}
		}
		if v, ok := out.get("compiler_failures"); ok {
			for _, x := range toArray(v) {
				if h, ok := x.(*rbHash); ok {
					cf := CompilerFailure{}
					if t, ok := h.get("type"); ok {
						cf.Type = in.toS(t)
					}
					if t, ok := h.get("version"); ok {
						cf.Version = in.toS(t)
					}
					if t, ok := h.get("exact_major_match"); ok {
						cf.ExactMajorMatch = truthy(t)
					}
					res.CompilerFailures = append(res.CompilerFailures, cf)
				}
			}
		}
		if v, ok := out.get("fetch_defined"); ok {
			res.FetchDefined = truthy(v)
		}
		if v, ok := out.get("source_modified_time"); ok {
			if n, ok := v.(int64); ok {
				res.SourceModifiedTime = n
			}
		}
	}
	return res, nil
}

// FormulaError is an exception a formula's code raised (BuildError for a
// failed command, Minitest::Assertion for a failed test, ...).
type FormulaError struct {
	Class, Msg, Where string
}

func (e *FormulaError) Error() string {
	if e.Class == "" || e.Class == "RuntimeError" || e.Class == "BuildError" {
		return e.Msg
	}
	return e.Msg + " (" + e.Class + ")"
}

// mbFormula is __mb_formula("info", name) → another formula's API hash or
// nil, or __mb_formula("names") → the core tap's formula names.
func (in *rbInterp) mbFormula(args []rbValue, line int) rbValue {
	switch in.toS(args[0]) {
	case "info":
		if in.run == nil || in.run.Lookup == nil {
			return nil
		}
		js := in.run.Lookup(in.toS(args[1]))
		if js == "" {
			return nil
		}
		return in.jsonParse(js, false, line)
	case "tap_file": // (path): fetched into TapPath if it is the tap's and missing
		p := in.toS(args[1])
		in.ensureTapFile(p)
		return p
	case "names":
		a := &rbArray{}
		if in.run != nil && in.run.FormulaNames != nil {
			for _, n := range in.run.FormulaNames() {
				a.v = append(a.v, n)
			}
		}
		return a
	}
	in.raise("ArgumentError", line, "unknown __mb_formula operation")
	return nil
}

// ensureTapFile fetches a missing file under the tap's directory (a file
// the formula requires or a local patch).
func (in *rbInterp) ensureTapFile(p string) {
	if in.run == nil || in.run.TapFile == nil || in.run.TapPath == "" {
		return
	}
	if _, err := os.Stat(p); err == nil {
		return
	}
	rel, err := filepath.Rel(in.run.TapPath, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return
	}
	_, _ = in.run.TapFile(rel)
}
