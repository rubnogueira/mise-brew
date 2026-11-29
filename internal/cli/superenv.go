package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// Homebrew builds with "superenv": compiler shims on PATH that inject the
// include/library paths of a formula's dependencies. mise-brew generates
// equivalent shims under <mise cache>/mise-brew/shims/super.

// shimsDir is Superenv.shims_path: Homebrew's shims/super.
// shimsDir is Superenv.shims_path: HOMEBREW_SHIMS_PATH/{linux,mac}/super/bin.
func shimsDir() string {
	osDir := "linux"
	if runtime.GOOS == "darwin" {
		osDir = "mac"
	}
	return filepath.Join(homebrewLibrary(), "Homebrew", "shims", osDir, "super", "bin")
}

// cxxFor maps a C compiler to its C++ counterpart: gcc-14 → g++-14,
// clang → clang++, clang-17 → clang++-17, cc → c++.
func cxxFor(cc string) string {
	dir, base := filepath.Split(cc)
	switch {
	case base == "llvm_clang":
		return base
	case strings.Contains(base, "clang"):
		i := strings.LastIndex(base, "clang") + len("clang")
		return dir + base[:i] + "++" + base[i:]
	case strings.Contains(base, "gcc"):
		i := strings.LastIndex(base, "gcc")
		return dir + base[:i] + "g++" + base[i+len("gcc"):]
	case base == "cc":
		return dir + "c++"
	}
	return "c++"
}

func sdkRoot() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	out, err := exec.Command("xcrun", "--show-sdk-path").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// depRoots returns opt prefixes of the formulae's dependencies (all of them, so
// keg-only ones are found too), followed by the Homebrew prefix.
func depRoots(formulae []string) []string {
	var roots []string
	seen := map[string]bool{}
	for _, f := range formulae {
		ff := homebrew.LookupFormula(f)
		if ff == nil {
			continue
		}
		for _, d := range recursiveDeps(ff, depFilter{build: true}) {
			d = homebrew.BaseName(d) // tap dependencies are keyed by their rack name
			if !seen[d] && homebrew.IsFormulaInstalled(d) {
				seen[d] = true
				roots = append(roots, filepath.Join(paths.OptDir(), d))
			}
		}
	}
	return append(roots, paths.BrewPrefix())
}

func buildEnv(formulae []string, std bool) [][2]string {
	p := paths.BrewPrefix()
	var pkg, inc, lib, cmake, aclocal []string
	for _, root := range depRoots(formulae) {
		for _, sub := range []string{"lib/pkgconfig", "share/pkgconfig"} {
			if paths.IsDir(filepath.Join(root, sub)) {
				pkg = append(pkg, filepath.Join(root, sub))
			}
		}
		if paths.IsDir(filepath.Join(root, "include")) {
			inc = append(inc, filepath.Join(root, "include"))
		}
		if paths.IsDir(filepath.Join(root, "lib")) {
			lib = append(lib, filepath.Join(root, "lib"))
		}
		if paths.IsDir(filepath.Join(root, "share", "aclocal")) {
			aclocal = append(aclocal, filepath.Join(root, "share", "aclocal"))
		}
		cmake = append(cmake, root)
	}
	cc := "clang"
	if runtime.GOOS == "linux" {
		cc = "gcc"
	}
	if v := os.Getenv("HOMEBREW_CC"); v != "" {
		cc = v
	}
	cxx := cxxFor(cc)
	if cc == "llvm_clang" && std {
		cc, cxx = filepath.Join(paths.OptDir(), "llvm", "bin", "clang"), filepath.Join(paths.OptDir(), "llvm", "bin", "clang++")
	}
	jobs := strconv.Itoa(runtime.NumCPU())
	if v := os.Getenv("HOMEBREW_MAKE_JOBS"); v != "" {
		jobs = v
	}
	sysPath := "/usr/bin:/bin:/usr/sbin:/sbin"
	env := [][2]string{
		{"HOMEBREW_CC", cc},
		{"HOMEBREW_CXX", cxx},
		{"MAKEFLAGS", "-j" + jobs},
		{"CMAKE_PREFIX_PATH", strings.Join(cmake, ":")},
		{"CMAKE_INCLUDE_PATH", strings.Join(inc, ":")},
		{"CMAKE_LIBRARY_PATH", strings.Join(lib, ":")},
		{"PKG_CONFIG_PATH", strings.Join(pkg, ":")},
		{"PKG_CONFIG_LIBDIR", "/usr/lib/pkgconfig"},
		{"ACLOCAL_PATH", strings.Join(aclocal, ":")},
		{"HOMEBREW_PREFIX", p},
		{"HOMEBREW_CELLAR", paths.Cellar()},
	}
	if git, err := exec.LookPath("git"); err == nil {
		env = append(env, [2]string{"HOMEBREW_GIT", git})
	}
	if sdk := sdkRoot(); sdk != "" {
		env = append(env, [2]string{"HOMEBREW_SDKROOT", sdk})
	}
	{
		var cpp, ld []string
		for _, i := range inc {
			cpp = append(cpp, "-I"+i)
		}
		for _, l := range lib {
			ld = append(ld, "-L"+l)
		}
		env = append(env,
			[2]string{"CC", cc}, [2]string{"CXX", cxx}, [2]string{"OBJC", cc}, [2]string{"OBJCXX", cxx},
			[2]string{"CFLAGS", "-Os -w -pipe"}, [2]string{"CXXFLAGS", "-Os -w -pipe"},
			[2]string{"CPPFLAGS", strings.Join(cpp, " ")}, [2]string{"LDFLAGS", strings.Join(ld, " ")},
			[2]string{"PATH", filepath.Join(p, "bin") + ":" + filepath.Join(p, "sbin") + ":" + sysPath})
		return env
	}
}

// envKeys are BuildEnvironment::KEYS: what `brew --env` shows, in order.
var envKeys = []string{"CC", "CXX", "LD", "OBJC", "OBJCXX", "HOMEBREW_CC", "CFLAGS", "CXXFLAGS", "CPPFLAGS", "LDFLAGS",
	"SDKROOT", "MAKEFLAGS", "CMAKE_PREFIX_PATH", "CMAKE_INCLUDE_PATH", "CMAKE_LIBRARY_PATH", "CMAKE_FRAMEWORK_PATH",
	"MACOSX_DEPLOYMENT_TARGET", "PKG_CONFIG_PATH", "PKG_CONFIG_LIBDIR", "HOMEBREW_DEBUG", "HOMEBREW_MAKE_JOBS",
	"HOMEBREW_VERBOSE", "all_proxy", "ftp_proxy", "http_proxy", "https_proxy", "no_proxy", "HOMEBREW_SVN", "HOMEBREW_GIT",
	"HOMEBREW_SDKROOT", "MAKE", "GIT", "CPP", "ACLOCAL_PATH", "PATH", "CPATH", "LD_LIBRARY_PATH", "LD_RUN_PATH",
	"LD_PRELOAD", "LIBRARY_PATH"}

// commandEnv is the environment `brew --env` and `brew sh` set up: the
// Stdenv, or superenv with deps as its dependencies.
func commandEnv(std bool, deps []envDep) [][2]string {
	if std {
		return buildEnv(nil, true)
	}
	return homebrewSuperenv(superenvOptions{deps: deps, compiler: selectCompiler(nil, nil, "", false)})
}

func envDepsOf(names []string) []envDep {
	var out []envDep
	for _, n := range names {
		if f := homebrew.LookupFormula(n); f != nil {
			out = append(out, envDep{name: f.Name, kegOnly: f.KegOnly, version: f.Versions.Stable})
		}
	}
	return out
}

func cmdEnv(args []string) {
	o := parseArgs(args, nil, nil)
	shell, _ := o.Val("shell")
	if o.Has("plain") {
		shell = "plain"
	}
	if shell == "auto" {
		shell = strings.TrimPrefix(filepath.Base(os.Getenv("SHELL")), "-")
	}
	if shell == "" && !ui.StdoutTTY {
		shell = "bash"
	}
	std := os.Getenv("HOMEBREW_ENV") == "std"
	env := map[string]string{}
	for _, kv := range mergeEnvPairs(os.Environ(), commandEnv(std, envDepsOf(o.Pos))) {
		env[kv[0]] = kv[1]
	}
	var keys []string
	for _, k := range envKeys {
		if _, ok := env[k]; ok {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		v := env[k]
		switch shell {
		case "fish":
			fmt.Printf("set -gx %s %s\n", k, fishQuote(v))
		case "csh", "tcsh":
			fmt.Printf("setenv %s %s;\n", k, cshQuote(v, ""))
		case "bash", "zsh", "sh", "ksh", "dash":
			fmt.Printf("export %s=\"%s\"\n", k, shDQ(v))
		default:
			if (k == "CC" || k == "CXX" || k == "OBJC" || k == "OBJCXX") && env["CC"] == env["HOMEBREW_CC"] {
				continue
			}
			line := k + ": " + v
			if k == "CC" || k == "CXX" || k == "LD" {
				if fi, err := os.Lstat(v); err == nil && fi.Mode()&os.ModeSymlink != 0 {
					if r, err := filepath.EvalSymlinks(v); err == nil {
						line += " => " + r
					}
				}
			}
			fmt.Println(line)
		}
	}
}

// mergeEnvPairs is env with pairs applied, as key/value pairs.
func mergeEnvPairs(base []string, pairs [][2]string) [][2]string {
	var out [][2]string
	for _, kv := range mergeEnv(base, pairs) {
		k, v, _ := strings.Cut(kv, "=")
		out = append(out, [2]string{k, v})
	}
	return out
}

func cmdSh(args []string) {
	o := parseArgs(args, nil, nil)
	envMode, _ := o.Val("env")
	std := envMode == "std"
	// superenv with the installed keg-only formulae as dependencies, and
	// brew's bin second on PATH (dev-cmd/sh.rb)
	var deps []envDep
	if !std {
		for _, n := range homebrew.InstalledFormulae() {
			if f := homebrew.LookupFormula(n); f != nil && f.KegOnly && paths.IsDir(filepath.Join(paths.OptDir(), n)) {
				deps = append(deps, envDep{name: f.Name, kegOnly: true, version: f.Versions.Stable})
			}
		}
	}
	pairs := commandEnv(std, deps)
	for i, kv := range pairs {
		if kv[0] == "PATH" {
			if std {
				pairs[i][1] = kv[1] + ":" + os.Getenv("PATH")
			} else if first, rest, ok := strings.Cut(kv[1], ":"); ok {
				pairs[i][1] = first + ":" + filepath.Join(paths.BrewPrefix(), "bin") + ":" + rest
			}
		}
	}
	if ui.Verbose {
		pairs = append(pairs, [2]string{"VERBOSE", "1"})
	}
	env := mergeEnv(os.Environ(), pairs)
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = "/bin/sh"
	}
	argv := []string{sh}
	// Keep the user's shell startup files from resetting PATH (and so the
	// shims), as Homebrew does for `brew sh`.
	switch filepath.Base(sh) {
	case "zsh":
		zdot := filepath.Join(paths.MiseBrewCacheDir(), "zdotdir")
		_ = os.MkdirAll(zdot, 0o755)
		_ = os.WriteFile(filepath.Join(zdot, ".zshrc"), []byte("PROMPT='brew %~%# '\n"), 0o644)
		env = mergeEnv(env, [][2]string{{"ZDOTDIR", zdot}})
	case "bash":
		argv = append(argv, "--norc", "--noprofile")
	}
	if c, ok := o.Val("cmd"); ok {
		argv = append(argv, "-c", c)
	} else {
		fmt.Println("Your shell has been configured to use Homebrew's build environment;\nthis should help you build stuff. Notably though, the system versions of\ngem and pip will ignore our configuration and insist on using the\nenvironment they were built under (mostly). Sadly, scons will also\nignore our configuration.\nWhen done, type `exit`.")
	}
	if err := syscall.Exec(sh, argv, env); err != nil {
		ui.Odie("%v", err)
	}
}

func cmdCommand(args []string) {
	if len(args) == 0 {
		ui.Odie("Invalid usage: This command requires at least 1 command argument.")
	}
	self, _ := os.Executable()
	for _, a := range args {
		c := canonical(a)
		if _, ok := commands[c]; ok {
			fmt.Println(self)
			continue
		}
		if !homebrew.ValidName(a) {
			ui.Odie("Unknown command: brew %s", a)
		}
		if p, err := exec.LookPath("brew-" + a); err == nil {
			fmt.Println(p)
			continue
		}
		if p, ok := aliasPath(a); ok && paths.FileExists(p) {
			fmt.Println(p)
			continue
		}
		ui.Odie("Unknown command: brew %s", a)
	}
}

// mergeEnv overrides (rather than duplicates) variables in base.
func mergeEnv(base []string, pairs [][2]string) []string {
	set := map[string]bool{}
	for _, kv := range pairs {
		set[kv[0]] = true
	}
	var out []string
	for _, e := range base {
		k, _, _ := strings.Cut(e, "=")
		if !set[k] {
			out = append(out, e)
		}
	}
	for _, kv := range pairs {
		out = append(out, kv[0]+"="+kv[1])
	}
	return out
}
