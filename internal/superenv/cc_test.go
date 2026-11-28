package superenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The shim's argument rewriting follows Homebrew's shims/super/cc.
func TestRefurbishArgs(t *testing.T) {
	root := t.TempDir()
	prefix := filepath.Join(root, "prefix")
	build := filepath.Join(root, "build")
	for _, d := range []string{filepath.Join(prefix, "include"), filepath.Join(prefix, "lib"), filepath.Join(prefix, "opt", "dep", "lib"),
		filepath.Join(prefix, "opt", "other", "lib"), build} {
		_ = os.MkdirAll(d, 0o755)
	}
	for k, v := range map[string]string{
		"HOMEBREW_CCCFG": "O", "HOMEBREW_PREFIX": prefix, "HOMEBREW_CELLAR": filepath.Join(prefix, "Cellar"),
		"HOMEBREW_OPT": filepath.Join(prefix, "opt"), "HOMEBREW_TEMP": filepath.Join(root, "tmp"), "HOMEBREW_CACHE": "",
		"HOMEBREW_OPTFLAGS": "-march=native", "HOMEBREW_OPTIMIZATION_LEVEL": "O2", "HOMEBREW_DEPENDENCIES": "dep",
		"HOMEBREW_ISYSTEM_PATHS": filepath.Join(prefix, "include"), "HOMEBREW_LIBRARY_PATHS": filepath.Join(prefix, "lib"),
		"HOMEBREW_FORMULA_BUILDPATH": build, "HOMEBREW_CC": "gcc-14", "HOMEBREW_RPATH_PATHS": "", "HOMEBREW_SDKROOT": "",
	} {
		t.Setenv(k, v)
	}
	os.Unsetenv("as_nl")
	if err := os.Chdir(build); err != nil {
		t.Fatal(err)
	}
	c := newCmd("gcc", []string{"-c", "x.c", "-O3", "-g", "-Wall", "-Wno-unused", "-march=haswell", "-I.", "-I" + filepath.Join(prefix, "include"),
		"-L" + filepath.Join(prefix, "opt", "dep", "lib"), "-L" + filepath.Join(prefix, "opt", "other", "lib"), "-L/opt/local/lib", "-pedantic"})
	got := strings.Join(c.argsOut(), " ")
	want := "-w -O2 -march=native -c x.c -Wno-unused -I. -L" + filepath.Join(prefix, "opt", "dep", "lib")
	if !strings.HasPrefix(got, want) {
		t.Errorf("args:\n got %s\nwant %s ...", got, want)
	}
	if c.tool() != "gcc-14" || c.mode() != "cc" {
		t.Errorf("tool, mode = %s, %s", c.tool(), c.mode())
	}
	if !strings.Contains(got, "-isystem"+filepath.Join(prefix, "include")) || !strings.Contains(got, "-ffile-prefix-map="+build+"=.") {
		t.Errorf("cppflags missing: %s", got)
	}
	// without refurbishing (no "O"), arguments are kept as they are
	t.Setenv("HOMEBREW_CCCFG", "")
	if got := newCmd("g++", []string{"-o", "x", "x.o", "-g"}).argsOut(); !strings.Contains(strings.Join(got, " "), "x.o -g") {
		t.Errorf("unrefurbished link: %v", got)
	}
	if newCmd("g++", nil).tool() != "g++-14" {
		t.Errorf("c++ tool = %s", newCmd("g++", nil).tool())
	}
}
