package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rubnogueira/mise-brew/internal/paths"
)

// A keg built from source links to its libraries where the build left them;
// fixDynamicLinkage points dylib IDs at the opt prefix, install names at
// the keg and Cellar rpaths at opt, as Homebrew's Keg#fix_dynamic_linkage.
func TestFixDynamicLinkage(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Mach-O linkage is macOS's")
	}
	for _, tool := range []string{"cc", "otool", "install_name_tool"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prefix := filepath.Join(root, "prefix")
	build := filepath.Join(root, "tmp", "foo-1.0")
	keg := filepath.Join(prefix, "Cellar", "foo", "1.0")
	for _, d := range []string{build, filepath.Join(keg, "lib"), filepath.Join(keg, "bin"), filepath.Join(prefix, "opt")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(keg, filepath.Join(prefix, "opt", "foo")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MISEBREW_PREFIX", prefix)
	t.Setenv("HOMEBREW_TEMP", filepath.Join(root, "tmp"))
	paths.PrefixCache = ""
	t.Cleanup(func() { paths.PrefixCache = "" })

	write := func(name, body string) string {
		p := filepath.Join(build, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = build
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	write("foo.c", "int foo(void) { return 42; }\n")
	write("main.c", "int foo(void);\nint main(void) { return foo() == 42 ? 0 : 1; }\n")
	// the library's install name is where the build made it; the program
	// links to that, with an rpath into the Cellar
	run("cc", "-dynamiclib", "-o", "libfoo.dylib", "foo.c", "-install_name", filepath.Join(build, "libfoo.dylib"))
	run("cc", "-o", "foo", "main.c", "-L.", "-lfoo", "-Wl,-rpath,"+filepath.Join(keg, "lib"))
	run("cp", "libfoo.dylib", filepath.Join(keg, "lib"))
	run("cp", "foo", filepath.Join(keg, "bin"))

	fixDynamicLinkage("foo", keg)

	lib, exe := filepath.Join(keg, "lib", "libfoo.dylib"), filepath.Join(keg, "bin", "foo")
	if id := machoID(lib); id != filepath.Join(prefix, "opt", "foo", "lib", "libfoo.dylib") {
		t.Errorf("dylib ID = %q", id)
	}
	links := machoLinks(exe)
	if len(links) == 0 || strings.Contains(strings.Join(links, " "), build) {
		t.Errorf("the program still links into the build directory: %v", links)
	}
	if rps := machoRpaths(exe); len(rps) != 1 || rps[0] != filepath.Join(prefix, "opt", "foo", "lib") {
		t.Errorf("rpaths = %v", rps)
	}
	// the build directory is gone; the program still runs (and, on arm64,
	// is still validly signed)
	if err := os.RemoveAll(build); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(exe).CombinedOutput(); err != nil {
		t.Errorf("%s after the fix: %v\n%s", exe, err, out)
	}
}
