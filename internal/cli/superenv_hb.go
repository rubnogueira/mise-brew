package cli

import (
	"embed"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/superenv"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// Homebrew's superenv (extend/ENV/super.rb with its Linux and macOS
// parts): the build environment, and Homebrew's own shims directory, where
// super/cc is mise-brew's Go port (internal/superenv) instead of Ruby.

//go:embed hbshims
var hbShims embed.FS

// homebrewLibrary stands in for HOMEBREW_LIBRARY: Homebrew/shims lives in it.
func homebrewLibrary() string { return filepath.Join(paths.MiseBrewCacheDir(), "Library") }

// installShims writes Homebrew's shims under HOMEBREW_LIBRARY, with
// super/cc calling this mise-brew, and returns Superenv.bin.
func installShims() string {
	root := filepath.Join(homebrewLibrary(), "Homebrew", "shims")
	self, _ := os.Executable()
	cc := "#!/bin/bash\n# superenv's cc shim (Library/Homebrew/shims/super/cc), run by mise-brew instead of Ruby\nexec " +
		shQuote(self) + " " + superenv.Arg + " \"$0\" \"$@\"\n"
	stamp := filepath.Join(root, ".misebrew")
	want := self + "\n" + cc
	if b, err := os.ReadFile(stamp); err != nil || string(b) != want {
		_ = os.RemoveAll(root)
		_ = fs.WalkDir(hbShims, "hbshims", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || p == "hbshims/links.txt" || p == "hbshims/NOTICE" {
				return nil
			}
			rel := strings.TrimPrefix(p, "hbshims/")
			data, _ := hbShims.ReadFile(p)
			dst := filepath.Join(root, rel)
			_ = os.MkdirAll(filepath.Dir(dst), 0o755)
			_ = os.WriteFile(dst, data, 0o755)
			return nil
		})
		_ = os.MkdirAll(filepath.Join(root, "super"), 0o755)
		_ = os.WriteFile(filepath.Join(root, "super", "cc"), []byte(cc), 0o755)
		if links, err := hbShims.ReadFile("hbshims/links.txt"); err == nil {
			for _, l := range strings.Split(string(links), "\n") {
				name, target, ok := strings.Cut(strings.TrimSpace(l), " ")
				if !ok {
					continue
				}
				dst := filepath.Join(root, strings.TrimPrefix(name, "./"))
				_ = os.MkdirAll(filepath.Dir(dst), 0o755)
				_ = os.Symlink(target, dst)
			}
		}
		_ = os.WriteFile(stamp, []byte(want), 0o644)
	}
	osDir := "linux"
	if runtime.GOOS == "darwin" {
		osDir = "mac"
	}
	bin := filepath.Join(root, osDir, "super", "bin")
	if r, err := filepath.EvalSymlinks(bin); err == nil {
		return r
	}
	return bin
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// --- compiler selection (CompilerSelector) ----------------------------------

var gnuGCCVersions = []string{"8", "9", "10", "11", "12", "13", "14", "15", "16"}
var gnuGCCRegexp = regexp.MustCompile(`^gcc-(8|9|10|11|12|13|14|15|16)$`)

type compilerChoice struct {
	typ, name, version string
}

func defaultCompiler() string {
	if runtime.GOOS == "darwin" {
		return "clang"
	}
	return "gcc"
}

func commandVersion(name string, re *regexp.Regexp) string {
	out, err := exec.Command(name, "--version").CombinedOutput()
	if err != nil {
		return ""
	}
	if m := re.FindStringSubmatch(string(out)); m != nil {
		return m[1]
	}
	return ""
}

// compilerVersion is DevelopmentTools' *_version for a compiler ("" when it
// is not installed).
func compilerVersion(name string) string {
	switch {
	case name == "gcc" || gnuGCCRegexp.MatchString(name):
		path := filepath.Join(paths.OptDir(), "gcc", "bin", name)
		if !paths.FileExists(path) {
			p, err := exec.LookPath(name)
			if err != nil {
				return ""
			}
			path = p
		}
		return commandVersion(path, regexp.MustCompile(`(\d+\.\d+(?:\.\d+)?)`))
	case name == "llvm_clang":
		return commandVersion(filepath.Join(paths.OptDir(), "llvm", "bin", "clang"), regexp.MustCompile(`clang version (\d+\.\d+\.\d+)`))
	case name == "clang":
		if runtime.GOOS == "darwin" {
			return commandVersion("/usr/bin/clang", regexp.MustCompile(`clang-(\d+(?:\.\d+)+)`))
		}
		return commandVersion("clang", regexp.MustCompile(`clang version (\d+\.\d+\.\d+)`))
	}
	return ""
}

func gccMajor(v string) string { return strings.SplitN(v, ".", 2)[0] }

func failsWith(f brewfile.CompilerFailure, c compilerChoice) bool {
	if f.Type != c.typ {
		return false
	}
	if f.Type != "gcc" {
		return version.Compare(f.Version, c.version) >= 0
	}
	fm, _ := strconv.Atoi(gccMajor(f.Version))
	cm, _ := strconv.Atoi(gccMajor(c.version))
	if f.ExactMajorMatch {
		return fm == cm && version.Compare(f.Version, c.version) >= 0
	}
	return fm >= cm
}

// selectCompiler is SharedEnvExtension#compiler with CompilerSelector:
// --cc wins; $HOMEBREW_CC is preferred unless the formula fails with it;
// otherwise the first of the default priority it does not fail with.
func selectCompiler(f *homebrew.Formula, failures []brewfile.CompilerFailure, cc string, testing bool) string {
	if cc != "" {
		return cc
	}
	priority := map[string][]string{"clang": {"clang", "llvm_clang", "gnu"}, "gcc": {"gnu", "gcc", "llvm_clang", "clang"}}[defaultCompiler()]
	if env := os.Getenv("HOMEBREW_CC"); env != "" {
		priority = append([]string{env}, priority...)
	} else if defaultCompiler() == "clang" && f != nil {
		var deps []string
		deps = append(deps, f.Dependencies...)
		if testing {
			deps = append(deps, f.TestDependencies...)
		} else {
			deps = append(deps, f.BuildDependencies...)
		}
		hasGCC, hasLLVM := false, false
		for _, d := range deps {
			hasGCC = hasGCC || regexp.MustCompile(`^gcc(?:@\d+)?$`).MatchString(d)
			hasLLVM = hasLLVM || d == "llvm"
		}
		if hasGCC && !hasLLVM {
			priority = []string{"clang", "gnu", "llvm_clang"}
		}
	}
	preferred := "14"
	if g := homebrew.LookupFormula("gcc"); g != nil {
		preferred = gccMajor(g.Versions.Stable)
	}
	for _, c := range priority {
		var candidates []compilerChoice
		switch c {
		case "gnu":
			vs := []string{}
			for _, v := range gnuGCCVersions {
				if v != preferred {
					vs = append(vs, v)
				}
			}
			vs = append(vs, preferred)
			for i := len(vs) - 1; i >= 0; i-- {
				candidates = append(candidates, compilerChoice{typ: "gcc", name: "gcc-" + vs[i]})
			}
		case "llvm":
			continue
		default:
			typ := c
			if gnuGCCRegexp.MatchString(c) {
				typ = "gcc"
			}
			candidates = append(candidates, compilerChoice{typ: typ, name: c})
		}
		for _, cand := range candidates {
			cand.version = compilerVersion(cand.name)
			if cand.version == "" {
				continue
			}
			bad := false
			for _, fl := range failures {
				if failsWith(fl, cand) {
					bad = true
				}
			}
			if !bad {
				return cand.name
			}
		}
	}
	return defaultCompiler()
}

// --- the environment ----------------------------------------------------------

type envDep struct {
	name    string
	build   bool
	kegOnly bool
	version string
}

func (d envDep) opt(sub ...string) string {
	return filepath.Join(append([]string{paths.OptDir(), d.name}, sub...)...)
}

// expandBuildDeps is Build#expand_deps: the formula's dependencies, theirs
// recursively, except test-only ones and the build dependencies of
// dependencies; build dependencies are kept without what they need.
func expandBuildDeps(f *homebrew.Formula, head bool) []envDep {
	var out []envDep
	seen := map[string]int{}
	var walk func(g *homebrew.Formula, root bool, stack map[string]bool)
	walk = func(g *homebrew.Formula, root bool, stack map[string]bool) {
		type d struct {
			name  string
			build bool
		}
		var direct []d
		if root {
			for _, n := range g.BuildDependencies {
				direct = append(direct, d{tapDepName(g, n), true})
			}
		}
		for _, n := range g.Dependencies {
			direct = append(direct, d{tapDepName(g, n), false})
		}
		for _, n := range g.RecommendedDependencies {
			direct = append(direct, d{tapDepName(g, n), false})
		}
		if root && head && g.HeadDependencies != nil {
			for _, n := range g.HeadDependencies.BuildDependencies {
				direct = append(direct, d{tapDepName(g, n), true})
			}
			for _, n := range g.HeadDependencies.Dependencies {
				direct = append(direct, d{tapDepName(g, n), false})
			}
		}
		for _, dep := range direct {
			base := homebrew.BaseName(dep.name)
			if stack[base] || base == g.Name {
				continue
			}
			dg := homebrew.LookupFormula(dep.name)
			if !dep.build && dg != nil {
				stack[base] = true
				walk(dg, false, stack)
				delete(stack, base)
			}
			if i, ok := seen[base]; ok {
				out[i].build = out[i].build && dep.build
				continue
			}
			e := envDep{name: base, build: dep.build}
			if dg != nil {
				e.kegOnly, e.version = dg.KegOnly, dg.Versions.Stable
				if dg.Name != "" {
					e.name = dg.Name
				}
			}
			seen[base] = len(out)
			out = append(out, e)
		}
	}
	walk(f, true, map[string]bool{f.Name: true})
	return out
}

// superenvOptions are setup_build_environment's arguments.
type superenvOptions struct {
	formula      *homebrew.Formula
	deps         []envDep
	compiler     string
	buildBottle  bool
	bottleArch   string
	debugSymbols bool
	head         bool
}

func existingPaths(ps ...string) string {
	var out []string
	seen := map[string]bool{}
	for _, p := range ps {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			out = append(out, p)
		}
	}
	return strings.Join(out, ":")
}

func makeJobs() string {
	if v := os.Getenv("HOMEBREW_MAKE_JOBS"); v != "" {
		return v
	}
	return strconv.Itoa(runtime.NumCPU())
}

// effectiveArch is ENV.effective_arch.
func effectiveArch(o superenvOptions) string {
	switch {
	case o.buildBottle && o.bottleArch != "":
		return o.bottleArch
	case o.buildBottle:
		return homebrew.OldestCPU()
	case runtime.GOOS == "linux":
		return "native"
	}
	return homebrew.OldestCPU()
}

func optimizationFlags(arch string) string {
	archFlag := func(a string) string { return "-march=" + a }
	native := archFlag("native")
	if runtime.GOOS == "linux" {
		a := os.Getenv("HOMEBREW_ARCH")
		if a == "" {
			a = "native"
		}
		native = archFlag(a)
	}
	flags := map[string]string{
		"dunno": "", "native": native, "ivybridge": "-march=ivybridge", "sandybridge": "-march=sandybridge",
		"westmere": "-march=westmere", "nehalem": "-march=nehalem", "core2": "-march=core2", "core": "-march=prescott",
		"arm_vortex_tempest": "", "armv6": "-march=armv6", "armv8": "-march=armv8-a", "ppc64": "-mcpu=powerpc64",
		"ppc64le": "-mcpu=powerpc64le",
	}
	if v, ok := flags[arch]; ok {
		return v
	}
	return archFlag(arch) // a bottle for a custom architecture
}

func rustflagsTargetCPU(arch string) string {
	switch arch {
	case "core":
		return "--codegen target-cpu=prescott"
	case "native", "ivybridge", "sandybridge", "westmere", "nehalem", "core2":
		return "--codegen target-cpu=" + arch
	}
	return ""
}

// homebrewSuperenv is Superenv#setup_build_environment's variables.
func homebrewSuperenv(o superenvOptions) [][2]string {
	bin := installShims()
	p := paths.BrewPrefix()
	cc := o.compiler
	cxx := strings.ReplaceAll(strings.ReplaceAll(cc, "gcc", "g++"), "clang", "clang++")
	ccVar, cxxVar := cc, cxx
	switch {
	case cc == "llvm_clang":
		ccVar, cxxVar = "clang", "clang++"
	case runtime.GOOS == "linux" && gnuGCCRegexp.MatchString(cc):
		ccVar, cxxVar = "gcc", "g++"
	}
	var kegOnly []envDep
	for _, d := range o.deps {
		if d.kegOnly {
			kegOnly = append(kegOnly, d)
		}
	}
	hasDep := func(names ...string) bool {
		for _, d := range o.deps {
			for _, n := range names {
				if d.name == n {
					return true
				}
			}
		}
		return false
	}
	// PATH: the shims, the dependencies' bins, Python's libexec/bin, then the system's
	pathParts := []string{bin}
	for _, d := range o.deps {
		pathParts = append(pathParts, d.opt("bin"))
	}
	var pythons []envDep
	for _, d := range o.deps {
		if regexp.MustCompile(`^python(@\d+(\.\d+)*)?$`).MatchString(d.name) {
			pythons = append(pythons, d)
		}
	}
	sort.Slice(pythons, func(i, j int) bool { return version.Compare(pythons[i].version, pythons[j].version) > 0 })
	for _, d := range pythons {
		pathParts = append(pathParts, d.opt("libexec", "bin"))
	}
	if runtime.GOOS == "linux" {
		for _, n := range []string{"binutils", "make"} {
			pathParts = append(pathParts, filepath.Join(paths.OptDir(), n, "bin"))
		}
	}
	pathParts = append(pathParts, "/usr/bin", "/bin", "/usr/sbin", "/sbin")
	if gnuGCCRegexp.MatchString(cc) {
		major := strings.TrimPrefix(cc, "gcc-")
		for _, n := range []string{"gcc@" + major, "gcc"} {
			if g := homebrew.LookupFormula(n); g != nil && gccMajor(g.Versions.Stable) == major {
				pathParts = append(pathParts, filepath.Join(paths.OptDir(), g.Name, "bin"))
				break
			}
		}
	}
	var pkgConfig []string
	for _, d := range o.deps {
		pkgConfig = append(pkgConfig, d.opt("lib", "pkgconfig"))
	}
	for _, d := range o.deps {
		pkgConfig = append(pkgConfig, d.opt("share", "pkgconfig"))
	}
	pkgLibdir := ""
	sdk := ""
	if runtime.GOOS == "darwin" {
		pkgLibdir = existingPaths("/usr/lib/pkgconfig")
		sdk = sdkRoot()
	}
	cccfg := ""
	if runtime.GOOS == "darwin" {
		if ld := ld64Version(); ld != "" {
			if version.Compare(ld, "711") >= 0 {
				cccfg += "f"
			}
			if version.Compare(ld, "1015.7") >= 0 && version.Compare(ld, "1022.1") <= 0 {
				cccfg += "c"
			}
		}
	}
	optLevel := "Os"
	if gnuGCCRegexp.MatchString(cc) || runtime.GOOS == "linux" {
		optLevel = "O2"
	}
	arch := effectiveArch(o)
	var cmakePrefix []string
	cmakePrefix = append(cmakePrefix, filepath.Dir(bin))
	for _, d := range kegOnly {
		cmakePrefix = append(cmakePrefix, d.opt())
	}
	cmakePrefix = append(cmakePrefix, p)
	var frameworks []string
	for _, d := range o.deps {
		frameworks = append(frameworks, d.opt("Frameworks"))
	}
	var aclocal []string
	for _, d := range kegOnly {
		aclocal = append(aclocal, d.opt("share", "aclocal"))
	}
	aclocal = append(aclocal, filepath.Join(p, "share", "aclocal"))
	isystem := []string{filepath.Join(p, "include")}
	var cmakeInclude, cmakeLibrary, extraLibs []string
	if runtime.GOOS == "darwin" && sdk != "" {
		gl := sdk + "/System/Library/Frameworks/OpenGL.framework/Versions/Current"
		isystem = append(isystem, gl+"/Headers")
		cmakeInclude = append(cmakeInclude, gl+"/Headers")
		if cc == "llvm_clang" {
			extraLibs = append(extraLibs, sdk+"/usr/lib", filepath.Join(paths.OptDir(), "llvm", "lib"))
		}
		extraLibs = append(extraLibs, gl+"/Libraries")
	}
	if runtime.GOOS == "linux" && hasGlibcAt(o.deps) {
		for _, q := range []string{"include", "include-fixed"} {
			if out, err := exec.Command(ccVar, "--print-file-name="+q).Output(); err == nil {
				isystem = append(isystem, strings.TrimSpace(string(out)))
			}
		}
	}
	var includes []string
	for _, d := range kegOnly {
		includes = append(includes, d.opt("include"))
	}
	var libs []string
	if gnuGCCRegexp.MatchString(cc) {
		major := strings.TrimPrefix(cc, "gcc-")
		for _, n := range []string{"gcc@" + major, "gcc"} {
			if g := homebrew.LookupFormula(n); g != nil && gccMajor(g.Versions.Stable) == major && homebrew.IsFormulaInstalled(g.Name) {
				libs = append(libs, filepath.Join(paths.OptDir(), g.Name, "lib", "gcc", major))
				break
			}
		}
	}
	for _, d := range kegOnly {
		if !regexp.MustCompile(`^llvm(@\d+)?$`).MatchString(d.name) {
			libs = append(libs, d.opt("lib"))
		}
	}
	libs = append(libs, filepath.Join(p, "lib"))
	libs = append(libs, extraLibs...)
	var names []string
	for _, d := range o.deps {
		names = append(names, d.name)
	}
	env := [][2]string{
		{"HOMEBREW_ENV", "super"},
		{"CC", ccVar}, {"OBJC", ccVar}, {"CXX", cxxVar}, {"OBJCXX", cxxVar}, {"HOMEBREW_CC", cc},
		{"MAKEFLAGS", "-j" + makeJobs()},
		{"RUSTC_WRAPPER", filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(bin))), "shared", "rustc_wrapper")},
		{"HOMEBREW_RUSTFLAGS", rustflagsTargetCPU(arch)},
		{"PATH", existingPaths(pathParts...)},
		{"PKG_CONFIG_PATH", existingPaths(pkgConfig...)},
		{"PKG_CONFIG_LIBDIR", pkgLibdir},
		{"HOMEBREW_CCCFG", cccfg},
		{"HOMEBREW_OPTIMIZATION_LEVEL", optLevel},
		{"HOMEBREW_BREW_FILE", filepath.Join(p, "bin", "brew")},
		{"HOMEBREW_PREFIX", p}, {"HOMEBREW_CELLAR", paths.Cellar()}, {"HOMEBREW_OPT", paths.OptDir()},
		{"HOMEBREW_TEMP", buildTemp()},
		{"HOMEBREW_OPTFLAGS", optimizationFlags(arch)},
		{"HOMEBREW_MAKE_JOBS", makeJobs()},
		{"CMAKE_PREFIX_PATH", existingPaths(cmakePrefix...)},
		{"CMAKE_FRAMEWORK_PATH", existingPaths(frameworks...)},
		{"CMAKE_INCLUDE_PATH", existingPaths(cmakeInclude...)},
		{"CMAKE_LIBRARY_PATH", existingPaths(cmakeLibrary...)},
		{"ACLOCAL_PATH", existingPaths(aclocal...)},
		{"HOMEBREW_ISYSTEM_PATHS", existingPaths(isystem...)},
		{"HOMEBREW_INCLUDE_PATHS", existingPaths(includes...)},
		{"HOMEBREW_LIBRARY_PATHS", existingPaths(libs...)},
		{"HOMEBREW_DEPENDENCIES", strings.Join(names, ",")},
		{"OPENSSL_NO_VENDOR", "1"}, {"GOTOOLCHAIN", "local"}, {"MATURIN_NO_INSTALL_RUST", "1"},
		{"HIDAPI_SYSTEM_HIDAPI", "1"}, {"PYZMQ_NO_BUNDLE", "1"}, {"SODIUM_INSTALL", "system"},
		{"BUNDLE_FORCE_RUBY_PLATFORM", "true"}, {"BUNDLE_VERSION", "system"}, {"BUNDLE_WITHOUT", "development:test"},
		{"OPAMNODEPEXTS", "1"}, {"OPAMYES", "1"},
		// what bin/brew and brew.sh export, which the shims read
		{"HOMEBREW_LIBRARY", homebrewLibrary()}, {"HOMEBREW_CACHE", paths.MiseBrewCacheDir()},
		{"HOMEBREW_SYSTEM", map[bool]string{true: "Macintosh", false: "Linux"}[runtime.GOOS == "darwin"]},
		{"HOMEBREW_PROCESSOR", processor()}, {"HOMEBREW_PHYSICAL_PROCESSOR", processor()},
		{"HOMEBREW_MACOS_OLDEST_ALLOWED", "11"}, {"HOMEBREW_OS_VERSION", homebrew.OSVersion()},
	}
	if hasDep("libtool") || (runtime.GOOS == "linux" && hasDep("bison")) {
		env = append(env, [2]string{"M4", filepath.Join(paths.OptDir(), "m4", "bin", "m4")})
	}
	if o.formula != nil {
		env = append(env, [2]string{"HOMEBREW_FORMULA_PREFIX", filepath.Join(paths.Cellar(), o.formula.Name, o.formula.PkgVersion())})
	}
	if o.debugSymbols {
		for i := range env {
			if env[i][0] == "HOMEBREW_CCCFG" {
				env[i][1] += "D"
			}
		}
	}
	if git, err := exec.LookPath("git"); err == nil {
		env = append(env, [2]string{"HOMEBREW_GIT", git})
	}
	switch runtime.GOOS {
	case "linux":
		if o.formula != nil {
			env = append(env, linuxRpathEnv(o.formula, o.head)...)
		}
		if runtime.GOARCH == "arm64" {
			env = append(env, [2]string{"JEMALLOC_SYS_WITH_LG_PAGE", "16"}, [2]string{"CGO_ENABLED", "0"})
			if v := compilerVersion("gcc"); v != "" && version.Compare(v, "9") >= 0 {
				for i := range env {
					if env[i][0] == "HOMEBREW_CCCFG" {
						env[i][1] += "b"
					}
				}
			}
		}
	case "darwin":
		if sdk != "" {
			env = append(env, [2]string{"HOMEBREW_SDKROOT", sdk})
		}
		macos := strconv.Itoa(homebrew.CurrentMacOSMajor())
		env = append(env, [2]string{"HOMEBREW_MACOSX_DEPLOYMENT_TARGET", macos},
			[2]string{"HOMEBREW_DEVELOPER_DIR", developerDir(sdk)},
			[2]string{"HOMEBREW_PREFER_CLT_PROXIES", "1"}, [2]string{"ZERO_AR_DATE", "1"})
		if homebrew.CurrentMacOSMajor() >= 14 {
			env = append(env, [2]string{"am_cv_func_iconv_works", "yes"})
		}
		if !hasDep("m4") && !paths.FileExists("/Library/Developer/CommandLineTools/usr/bin/m4") {
			if gm4, err := exec.LookPath("gm4"); err == nil {
				env = append(env, [2]string{"M4", gm4})
			}
		}
		if out, err := exec.Command("/usr/bin/perl", "-e", `printf "%vd", $^V`).Output(); err == nil {
			if m := regexp.MustCompile(`^(\d+\.\d+)`).FindStringSubmatch(string(out)); m != nil {
				env = append(env, [2]string{"VERSIONER_PERL_VERSION", m[1]})
			}
		}
	}
	return env
}

func hasGlibcAt(deps []envDep) bool {
	for _, d := range deps {
		if strings.HasPrefix(d.name, "glibc@") {
			return true
		}
	}
	return false
}

func processor() string {
	switch {
	case runtime.GOOS == "darwin" && runtime.GOARCH == "amd64":
		return "Intel"
	case runtime.GOARCH == "arm64" && runtime.GOOS == "darwin":
		return "arm64"
	case runtime.GOARCH == "arm64":
		return "aarch64"
	}
	return "x86_64"
}

func developerDir(sdk string) string {
	if strings.Contains(sdk, "Xcode") {
		if out, err := exec.Command("xcode-select", "-p").Output(); err == nil {
			return strings.TrimSpace(string(out))
		}
	}
	return "/Library/Developer/CommandLineTools"
}

func ld64Version() string {
	out, err := exec.Command("ld", "-v").CombinedOutput()
	if err != nil && len(out) == 0 {
		return ""
	}
	if m := regexp.MustCompile(`PROJECT:(?:ld64|ld)-([\d.]+)`).FindStringSubmatch(string(out)); m != nil {
		return m[1]
	}
	return ""
}
