// Package superenv is Homebrew's superenv compiler shim
// (Library/Homebrew/shims/super/cc, a Ruby script in Homebrew) in Go: it
// rewrites a build's compiler and linker arguments — dropping flags that
// break or de-optimise builds, adding the optimisation flags, include,
// library and rpath paths superenv chose — and runs the real tool.
package superenv

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// Arg is the first argument of mise-brew run as the cc shim:
// `mise-brew __superenv-cc $0 args...`.
const Arg = "__superenv-cc"

var cxxRegex = regexp.MustCompile(`(?:c|g|clang)\+\+`)

type cmd struct {
	arg0                string
	args, positional    []string
	config              string
	prefix, cellar, opt string
	cachedir, tmpdir    string
	sysroot             string
	optflags            []string
	deps                map[string]bool
	formulaPrefix       string
	formulaBuildpath    string
	selfDir, buildDir   string
	kegDirs, prefixDirs []string
	kegRegex            *regexp.Regexp
	lset, iset          map[string]bool
	toolName            string
}

func getenv(k string) string { return os.Getenv(k) }

func newCmd(arg0 string, args []string) *cmd {
	c := &cmd{arg0: arg0}
	if i := indexOf(args, "--"); i >= 0 {
		c.args, c.positional = args[:i], args[i:]
	} else {
		c.args = args
	}
	c.config = getenv("HOMEBREW_CCCFG")
	c.prefix, c.cellar = getenv("HOMEBREW_PREFIX"), getenv("HOMEBREW_CELLAR")
	c.cachedir, c.opt = getenv("HOMEBREW_CACHE"), getenv("HOMEBREW_OPT")
	c.tmpdir, c.sysroot = getenv("HOMEBREW_TEMP"), getenv("HOMEBREW_SDKROOT")
	c.optflags = strings.Fields(getenv("HOMEBREW_OPTFLAGS"))
	c.deps = map[string]bool{}
	for _, d := range strings.Split(getenv("HOMEBREW_DEPENDENCIES"), ",") {
		if d != "" {
			c.deps[d] = true
		}
	}
	c.formulaPrefix, c.formulaBuildpath = getenv("HOMEBREW_FORMULA_PREFIX"), getenv("HOMEBREW_FORMULA_BUILDPATH")
	if c.formulaPrefix != "" {
		c.selfDir = canonicalPath(c.formulaPrefix) + "/"
	}
	if c.formulaBuildpath != "" {
		c.buildDir = canonicalPath(c.formulaBuildpath)
	}
	var alts []string
	for _, d := range []string{c.opt, c.cellar} {
		cd := canonicalPath(d)
		c.kegDirs = append(c.kegDirs, cd)
		alts = append(alts, regexp.QuoteMeta(cd))
	}
	for _, d := range []string{c.prefix, c.cachedir, c.tmpdir} {
		if d != "" {
			c.prefixDirs = append(c.prefixDirs, canonicalPath(d))
		}
	}
	c.kegRegex = regexp.MustCompile(`(` + strings.Join(alts, "|") + `)/([\w+\-.@]+)(?:/|$)`)
	return c
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

func contains(s []string, v string) bool { return indexOf(s, v) >= 0 }

func (c *cmd) mode() string {
	switch {
	case c.arg0 == "cpp":
		return "cpp"
	case c.arg0 == "ld" || c.arg0 == "ld.gold" || c.arg0 == "gold":
		return "ld"
	case contains(c.args, "-c"):
		if cxxRegex.MatchString(c.arg0) {
			return "cxx"
		}
		return "cc"
	case contains(c.args, "-xc++-header") || consecutive(c.args, "-x", "c++-header"):
		return "cxx"
	case contains(c.args, "-E"):
		return "ccE"
	case cxxRegex.MatchString(c.arg0):
		return "cxxld"
	}
	return "ccld"
}

func consecutive(s []string, a, b string) bool {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == a && s[i+1] == b {
			return true
		}
	}
	return false
}

var (
	cxxToolRe = regexp.MustCompile(`\w\+\+(-\d+(\.\d)?)?$`)
	gccCcRe   = regexp.MustCompile(`(g)?cc(-\d+(\.\d)?)?$`)
)

func (c *cmd) tool() string {
	if c.toolName != "" {
		return c.toolName
	}
	cc := getenv("HOMEBREW_CC")
	switch {
	case c.arg0 == "ld":
		c.toolName = "ld"
	case c.arg0 == "gold" || c.arg0 == "ld.gold":
		c.toolName = "ld.gold"
	case c.arg0 == "cpp":
		c.toolName = "cpp"
	case cxxToolRe.MatchString(c.arg0):
		switch {
		case cc == "llvm_clang":
			c.toolName = getenv("HOMEBREW_PREFIX") + "/opt/llvm/bin/clang++"
		case cc == "swift_clang":
			c.toolName = getenv("HOMEBREW_PREFIX") + "/opt/swift/libexec/usr/bin/clang++"
		case strings.Contains(cc, "clang"):
			c.toolName = "clang++"
		default:
			if m := gccCcRe.FindStringSubmatch(cc); m != nil {
				c.toolName = "g++" + m[2]
			}
		}
	default:
		switch cc {
		case "llvm_clang":
			c.toolName = getenv("HOMEBREW_PREFIX") + "/opt/llvm/bin/clang"
		case "swift_clang":
			c.toolName = getenv("HOMEBREW_PREFIX") + "/opt/swift/libexec/usr/bin/clang"
		default:
			c.toolName = cc
		}
	}
	return c.toolName
}

func (c *cmd) has(flag byte) bool { return strings.IndexByte(c.config, flag) >= 0 }

func (c *cmd) configure() bool { _, ok := os.LookupEnv("as_nl"); return ok }

func (c *cmd) argsOut() []string {
	if len(c.args) == 1 && c.args[0] == "-v" {
		return append([]string(nil), c.args...)
	}
	var args []string
	if !c.has('O') || c.mode() == "ld" || c.configure() {
		args = append([]string(nil), c.args...)
	} else {
		args = c.refurbishedArgs()
	}
	if c.sysroot != "" {
		if c.tool() == "ld" {
			args = append(args, "-syslibroot", c.sysroot)
		} else {
			args = append(args, "-isysroot"+c.sysroot, "--sysroot="+c.sysroot)
		}
	}
	var out []string
	switch c.mode() {
	case "ccld":
		out = concat(c.cflags(), args, c.cppflags(), c.ldflags())
	case "cxxld":
		out = concat(c.cxxflags(), args, c.cppflags(), c.ldflags())
	case "cc":
		out = concat(c.cflags(), args, c.cppflags())
	case "cxx":
		out = concat(c.cxxflags(), args, c.cppflags())
	case "ccE", "cpp":
		out = concat(args, c.cppflags())
	case "ld":
		out = concat(c.ldflags(), args)
	}
	return append(out, c.positional...)
}

func concat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func (c *cmd) refurbishedArgs() []string {
	c.lset, c.iset = map[string]bool{}, map[string]bool{}
	for _, p := range append(c.pathSplit("HOMEBREW_LIBRARY_PATHS"), c.systemLibraryPaths()...) {
		if cp := canonicalPath(p); !c.dependencyPath(cp) {
			c.lset[cp] = true
		}
	}
	for _, p := range append(c.pathSplit("HOMEBREW_ISYSTEM_PATHS"), c.pathSplit("HOMEBREW_INCLUDE_PATHS")...) {
		c.iset[canonicalPath(p)] = true
	}
	var args []string
	i := 0
	next := func() (string, bool) {
		if i >= len(c.args) {
			return "", false
		}
		v := c.args[i]
		i++
		return v, true
	}
	for {
		arg, ok := next()
		if !ok {
			break
		}
		switch {
		case arg == "-arch":
			v, _ := next()
			if c.has('K') {
				args = append(args, arg, v)
			}
		case arg == "-m32" || arg == "-m64":
			if c.has('K') {
				args = append(args, arg)
			}
		case strings.HasPrefix(arg, "-Xarch_"):
			v, _ := next()
			if r := c.refurbishArg(v, next); len(r) > 0 {
				args = append(append(args, arg), r...)
			}
		default:
			args = append(args, c.refurbishArg(arg, next)...)
		}
	}
	return args
}

var (
	dropRe   = regexp.MustCompile(`^(?:-g\d?|-gstabs\d+|-gstabs\+|-ggdb\d?|-mtune=.+|-mcpu=.+|-O[0-9zs]?|-fast|-no-cpp-precomp|-pedantic|-pedantic-errors|-Wno-long-double|-Wno-unused-but-set-variable)$`)
	clangBad = regexp.MustCompile(`^(?:-fopenmp|-lgomp|-mno-fused-madd|-fforce-addr|-fno-defer-pop|-mno-dynamic-no-pic|-fearly-inlining|-f(?:no-)?inline-functions-called-once.*|-finline-limit.*|-f(?:no-)?check-new.*|-fno-delete-null-pointer-checks|-fcaller-saves|-fthread-jumps|-fno-reorder-blocks|-fcse-skip-blocks|-frerun-cse-after-loop|-frerun-loop-opt|-fcse-follow-jumps|-fno-regmove|-fno-for-scope|-fno-tree-pre|-fno-tree-dominator-opts|-fuse-linker-plugin|-frounding-math)$`)
	minRe    = regexp.MustCompile(`-mmacosx-version-min=(\d+)(?:\.\d+)*`)
	keepWRe  = regexp.MustCompile(`^(?:-W[alp],|-Wno-)|^-Werror=implicit-function-declaration$`)
	sysrootA = regexp.MustCompile(`^(?:-isysroot=|--sysroot=)`)
	sysrootB = regexp.MustCompile(`^(?:-isysroot|--sysroot)(.+)?$`)
	incRe    = regexp.MustCompile(`^-I(.+)?$`)
	libRe    = regexp.MustCompile(`^-L(.+)?$`)
)

func (c *cmd) refurbishArg(arg string, next func() (string, bool)) []string {
	var args []string
	tool := c.tool()
	mac := runtime.GOOS == "darwin"
	switch {
	case dropRe.MatchString(arg):
	case strings.HasPrefix(arg, "-march=") && len(arg) > len("-march="):
		if c.has('d') {
			args = append(args, arg)
		}
	case clangBad.MatchString(arg):
		if !strings.HasPrefix(tool, "clang") {
			args = append(args, arg)
		}
	case arg == "-Xpreprocessor" || arg == "-Xclang":
		v, _ := next()
		args = append(args, arg, v)
	case minRe.MatchString(arg):
		m := minRe.FindStringSubmatch(arg)
		oldest := getenv("HOMEBREW_MACOS_OLDEST_ALLOWED")
		if n, _ := strconv.Atoi(m[1]); oldest != "" {
			if o, _ := strconv.Atoi(oldest); n < o {
				arg = "-mmacosx-version-min=" + oldest
			}
		}
		args = append(args, arg)
	case arg == "--fast-math":
		if strings.HasPrefix(tool, "clang") {
			arg = "-ffast-math"
		}
		args = append(args, arg)
	case arg == "-Wno-deprecated-register":
		if !regexp.MustCompile(`^g..-4.[02]`).MatchString(tool) {
			args = append(args, arg)
		}
	case strings.HasPrefix(arg, "-Wl,-z,defs"):
	case keepWRe.MatchString(arg):
		args = append(args, arg)
	case strings.HasPrefix(arg, "-W"):
		// prune warnings
	case arg == "-macosx_version_min" || arg == "-dylib_install_name":
		v, _ := next()
		args = append(args, "-Wl,"+arg+","+v)
	case arg == "-multiply_definedsuppress":
		args = append(args, "-Wl,-multiply_defined,suppress")
	case arg == "-undefineddynamic_lookup":
		args = append(args, "-Wl,-undefined,dynamic_lookup")
	case sysrootA.MatchString(arg):
		sdk := arg[strings.IndexByte(arg, '=')+1:]
		if !mac || !strings.Contains(strings.ToLower(sdk), "osx") {
			args = append(args, arg)
		}
	case sysrootB.MatchString(arg):
		sdk := chuzzle(sysrootB.FindStringSubmatch(arg)[1])
		if mac {
			if sdk == "" {
				sdk, _ = next()
			}
			if !strings.Contains(strings.ToLower(sdk), "osx") && sdk != "" {
				args = append(args, "-isysroot"+sdk)
			}
		} else {
			args = append(args, arg)
			if sdk == "" {
				v, _ := next()
				args = append(args, v)
			}
		}
	case arg == "-dylib":
		args = append(args, "-Wl,"+arg)
	case incRe.MatchString(arg):
		val := chuzzle(incRe.FindStringSubmatch(arg)[1])
		if val == "" {
			val, _ = next()
		}
		path := canonicalPath(val)
		if c.keep(path) && !c.iset[path] {
			c.iset[path] = true
			args = append(args, "-I"+val)
		}
	case libRe.MatchString(arg):
		val := chuzzle(libRe.FindStringSubmatch(arg)[1])
		if val == "" {
			val, _ = next()
		}
		path := canonicalPath(val)
		if c.keep(path) && !c.lset[path] {
			c.lset[path] = true
			args = append(args, "-L"+val)
		}
	default:
		args = append(args, arg)
	}
	return args
}

func (c *cmd) dependencyPath(path string) bool {
	for _, d := range c.kegDirs {
		if d != "" && strings.HasPrefix(path, d) {
			m := c.kegRegex.FindStringSubmatch(path)
			return m != nil && c.deps[m[2]]
		}
	}
	return false
}

func (c *cmd) keep(path string) bool {
	if c.selfDir != "" && strings.HasPrefix(path, c.selfDir) {
		return true
	}
	for _, d := range c.kegDirs {
		if d != "" && strings.HasPrefix(path, d) {
			return c.dependencyPath(path)
		}
	}
	if c.buildDir != "" && (path == c.buildDir || strings.HasPrefix(path, c.buildDir+"/")) {
		return true
	}
	for _, d := range c.prefixDirs {
		if strings.HasPrefix(path, d) {
			return true
		}
	}
	for _, p := range []string{"/opt/local", "/opt/boxen/homebrew", "/opt/X11", "/sw", "/usr/X11"} {
		if strings.HasPrefix(path, p) {
			return false
		}
	}
	if c.prefix != "/usr/local" && strings.HasPrefix(path, "/usr/local") {
		return false
	}
	return runtime.GOOS == "darwin"
}

func (c *cmd) cflags() []string {
	var args []string
	if !c.has('O') && !c.configure() {
		return args
	}
	tool := c.tool()
	if runtime.GOOS == "darwin" && (tool == "clang" || tool == "clang++") &&
		getenv("HOMEBREW_PROCESSOR") == "Intel" && getenv("HOMEBREW_PHYSICAL_PROCESSOR") == "arm64" {
		args = append(args, "-arch", "x86_64")
	}
	if !c.configure() {
		args = append(args, "-w")
	}
	args = append(args, "-"+getenv("HOMEBREW_OPTIMIZATION_LEVEL"))
	for _, opt := range c.optflags {
		flag, _, _ := strings.Cut(opt, "=")
		provided := false
		for _, a := range c.args {
			if strings.HasPrefix(a, flag) {
				provided = true
			}
		}
		if !c.has('d') || !provided {
			args = append(args, opt)
		}
	}
	if regexp.MustCompile(`c[89]9`).MatchString(c.arg0) {
		args = append(args, "-std="+c.arg0)
	}
	if c.has('D') {
		args = append(args, "-g")
	}
	return args
}

func (c *cmd) cxxflags() []string {
	args := c.cflags()
	if c.has('x') {
		args = append(args, "-std=c++11")
	}
	if c.has('g') {
		args = append(args, "-stdlib=libc++")
	}
	if c.has('h') {
		args = append(args, "-stdlib=libstdc++")
	}
	return args
}

func (c *cmd) cppflags() []string {
	args := append(pathFlags("-isystem", c.pathSplit("HOMEBREW_ISYSTEM_PATHS")), pathFlags("-I", c.pathSplit("HOMEBREW_INCLUDE_PATHS"))...)
	for d := range c.deps {
		if strings.HasPrefix(d, "glibc@") {
			args = append(args, "-nostdinc")
			break
		}
	}
	if c.formulaBuildpath != "" && !c.has('D') {
		args = append(args, "-ffile-prefix-map="+c.formulaBuildpath+"=.")
	}
	if c.has('b') {
		args = append(args, "-mbranch-protection=standard")
	}
	return args
}

func (c *cmd) ldflags() []string {
	args := pathFlags("-L", c.pathSplit("HOMEBREW_LIBRARY_PATHS"))
	switch runtime.GOOS {
	case "darwin":
		return c.ldflagsMac(args)
	case "linux":
		return c.ldflagsLinux(args)
	}
	return args
}

func (c *cmd) ldflagsMac(args []string) []string {
	switch c.mode() {
	case "ld":
		args = append(args, "-headerpad_max_install_names")
		if c.has('w') {
			args = append(args, "-no_weak_imports")
		}
		if c.noFixupChains() {
			args = append(args, "-no_fixup_chains")
		}
		if c.osoPrefix() && c.formulaBuildpath != "" {
			args = append(args, "-oso_prefix", c.formulaBuildpath)
		}
		if c.ldClassic() {
			args = append(args, "-ld_classic")
		}
	case "ccld", "cxxld":
		args = append(args, "-Wl,-headerpad_max_install_names")
		if c.has('w') {
			args = append(args, "-Wl,-no_weak_imports")
		}
		if c.noFixupChains() {
			args = append(args, "-Wl,-no_fixup_chains")
		}
		if c.osoPrefix() && c.formulaBuildpath != "" {
			args = append(args, "-Wl,-oso_prefix,"+c.formulaBuildpath)
		}
		if c.ldClassic() {
			args = append(args, "-Wl,-ld_classic")
		}
	}
	return args
}

func (c *cmd) ldflagsLinux(args []string) []string {
	glibc := ""
	for d := range c.deps {
		if strings.HasPrefix(d, "glibc@") {
			glibc = d
		}
	}
	wl := ""
	if c.mode() != "ld" {
		wl = "-Wl,"
		if glibc != "" {
			args = append(args, "-B"+c.opt+"/"+glibc+"/lib")
		} else {
			args = append(args, "-B"+c.opt+"/glibc/lib")
		}
	}
	seen := map[string]bool{}
	for _, p := range c.pathSplit("HOMEBREW_RPATH_PATHS") {
		if !seen[p] {
			seen[p] = true
			args = append(args, wl+"-rpath="+p)
		}
	}
	if dl := chuzzle(getenv("HOMEBREW_DYNAMIC_LINKER")); dl != "" {
		args = append(args, wl+"--dynamic-linker="+dl)
	}
	if glibc != "" {
		args = append(args, wl+"-rpath-link="+c.opt+"/"+glibc+"/lib")
	} else {
		args = append(args, wl+"-rpath-link="+c.opt+"/glibc/lib")
	}
	return args
}

func (c *cmd) systemLibraryPaths() []string {
	paths := []string{c.sysroot + "/usr/lib"}
	if c.sysroot == "" && getenv("SDKROOT") == "" {
		paths = append(paths, "/usr/local/lib")
	}
	return paths
}

func (c *cmd) linkerFlags() []string {
	var out []string
	for _, a := range c.args {
		if strings.HasPrefix(a, "-Wl,") {
			out = append(out, strings.Split(strings.TrimPrefix(a, "-Wl,"), ",")...)
		}
	}
	return out
}

func (c *cmd) callsLd() bool {
	switch c.mode() {
	case "ld":
		return true
	case "ccld", "cxxld":
	default:
		return false
	}
	last := ""
	for _, a := range c.args {
		if strings.HasPrefix(a, "-fuse-ld=") {
			last = strings.TrimSpace(a)
		}
	}
	if last == "" {
		return true
	}
	v := last[strings.IndexByte(last, '=')+1:]
	return v == "ld" || strings.HasSuffix(v, "/usr/bin/ld")
}

func (c *cmd) noFixupChains() bool {
	if !c.has('f') || !c.callsLd() {
		return false
	}
	return consecutive(c.args, "-undefined", "dynamic_lookup") || consecutive(c.linkerFlags(), "-undefined", "dynamic_lookup") ||
		contains(c.args, "-undefineddynamic_lookup")
}

func (c *cmd) osoPrefix() bool { return !c.configure() && !c.has('D') }

func (c *cmd) ldClassic() bool {
	if !c.has('c') || !c.callsLd() {
		return false
	}
	return contains(c.args, "-dead_strip_dylibs") || contains(c.linkerFlags(), "-dead_strip_dylibs")
}

func (c *cmd) pathSplit(key string) []string {
	v := getenv(key)
	if v == "" {
		return nil
	}
	return strings.Split(v, string(os.PathListSeparator))
}

func pathFlags(prefix string, paths []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range paths {
		if seen[p] {
			continue
		}
		seen[p] = true
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			out = append(out, prefix+p)
		}
	}
	return out
}

func chuzzle(v string) string { return strings.TrimRight(v, "\r\n") }

// canonicalPath is GNU realpath -m: the existing part resolved, the rest kept.
func canonicalPath(p string) string {
	if p == "" {
		return p
	}
	if abs, err := filepath.Abs(p); err == nil { // Pathname#realpath is absolute
		p = abs
	}
	existing := p
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return p
		}
		existing = parent
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return p
	}
	rel, err := filepath.Rel(existing, p)
	if err != nil || rel == "." {
		return real
	}
	return filepath.Join(real, rel)
}

func logCall(basename string, argv []string, tool string, args []string) {
	logPath := getenv("HOMEBREW_CC_LOG_PATH")
	if logPath == "" {
		return
	}
	in := map[string]bool{}
	for _, a := range argv {
		in[a] = true
	}
	out := map[string]bool{}
	for _, a := range args {
		out[a] = true
	}
	var adds, dels []string
	for _, a := range args {
		if !in[a] {
			adds = append(adds, a)
		}
	}
	for _, a := range argv {
		if !out[a] {
			dels = append(dels, a)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s called with: %s\n", basename, strings.Join(argv, " "))
	if len(dels) > 0 {
		fmt.Fprintf(&b, "superenv removed:  %s\n", strings.Join(dels, " "))
	}
	if len(adds) > 0 {
		fmt.Fprintf(&b, "superenv added:    %s\n", strings.Join(adds, " "))
	}
	fmt.Fprintf(&b, "superenv executed: %s %s\n\n", tool, strings.Join(args, " "))
	f, err := os.OpenFile(strings.TrimSuffix(logPath, ".log")+".cc.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err == nil {
		f.WriteString(b.String())
		f.Close()
	}
}

// Main runs the shim: shim is the path it was invoked as ($0).
func Main(shim string, argv []string) {
	if cc := getenv("HOMEBREW_CC"); cc == "" || cc == "cc" {
		os.Setenv("HOMEBREW_CC", "clang")
	}
	if v, ok := os.LookupEnv("HOMEBREW_LD_LIBRARY_PATH"); ok {
		os.Setenv("LD_LIBRARY_PATH", v)
	} else {
		os.Unsetenv("LD_LIBRARY_PATH")
	}
	dir, base := filepath.Split(shim)
	c := newCmd(base, argv)
	tool := c.tool()
	args := c.argsOut()
	logCall(base, argv, tool, args)
	if runtime.GOOS == "darwin" {
		if !deploymentTargetSet() {
			if t := getenv("HOMEBREW_MACOSX_DEPLOYMENT_TARGET"); t != "" {
				os.Setenv("MACOSX_DEPLOYMENT_TARGET", t)
			}
		}
		execOrDie(filepath.Join(dir, "xcrun"), append([]string{"xcrun", tool}, args...))
	}
	superbin, _ := filepath.EvalSymlinks(filepath.Clean(dir))
	var keep []string
	for _, p := range strings.Split(getenv("PATH"), ":") {
		if r, err := filepath.EvalSymlinks(p); err == nil && r == superbin {
			continue
		}
		keep = append(keep, p)
	}
	path := strings.Join(append([]string{getenv("HOMEBREW_PREFIX") + "/bin"}, keep...), ":")
	os.Setenv("PATH", path)
	exe := tool
	if !strings.Contains(tool, "/") {
		exe = lookPath(tool, path)
	}
	if exe == "" {
		fmt.Fprintf(os.Stderr, "%s: No such file or directory - %s\n", base, tool)
		os.Exit(127)
	}
	execOrDie(exe, append([]string{tool}, args...))
}

func deploymentTargetSet() bool {
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if strings.HasSuffix(k, "_DEPLOYMENT_TARGET") && regexp.MustCompile(`^[A-Z]+_DEPLOYMENT_TARGET$`).MatchString(k) && v != "" {
			return true
		}
	}
	return false
}

func lookPath(name, path string) string {
	for _, d := range strings.Split(path, ":") {
		if d == "" {
			continue
		}
		p := filepath.Join(d, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

func execOrDie(path string, argv []string) {
	err := syscall.Exec(path, argv, os.Environ())
	fmt.Fprintf(os.Stderr, "%s: %v\n", argv[0], err)
	os.Exit(127)
}
