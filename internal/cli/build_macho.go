package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// fixDynamicLinkage is Keg#fix_dynamic_linkage on macOS (extend/os/mac/
// keg_relocate.rb) for a keg built from source: dylib IDs move to the
// formula's opt prefix, relative and build-directory install names become
// real paths, Cellar rpaths become opt rpaths and build-directory rpaths are
// dropped; changed binaries are re-signed.
func fixDynamicLinkage(name, keg string) {
	if runtime.GOOS != "darwin" {
		return
	}
	opt := filepath.Join(paths.OptDir(), name)
	buildDirs := []string{buildTemp(), "/private/tmp", "/tmp"}
	inBuildDir := func(p string) bool {
		for _, d := range buildDirs {
			if d != "" && strings.HasPrefix(p, strings.TrimSuffix(d, "/")+"/") {
				return true
			}
		}
		return false
	}
	_ = filepath.Walk(keg, func(file string, fi os.FileInfo, err error) error {
		if err != nil || !fi.Mode().IsRegular() || !isBinaryObject(file) {
			return nil
		}
		var args []string
		id := machoID(file)
		if id != "" {
			rel, _ := filepath.Rel(keg, filepath.Dir(file))
			if want := filepath.Join(opt, rel, filepath.Base(id)); want != id {
				args = append(args, "-id", want)
			}
		}
		exe := id == "" && fi.Mode()&0o111 != 0
		for _, lib := range machoLinks(file) {
			if strings.HasPrefix(lib, "/") && !inBuildDir(lib) {
				continue
			}
			if strings.HasPrefix(lib, "@") && !inBuildDir(lib) {
				continue // @rpath, @loader_path, @executable_path
			}
			want := ""
			base := filepath.Base(lib)
			switch {
			case !exe && paths.FileExists(filepath.Join(filepath.Dir(file), lib)):
				want = "@loader_path/" + lib
			case exe && paths.FileExists(filepath.Join(keg, "lib", lib)):
				want = filepath.Join(keg, "lib", lib)
			case exe && paths.FileExists(filepath.Join(keg, "libexec", "lib", lib)):
				want = filepath.Join(keg, "libexec", "lib", lib)
			case paths.FileExists(filepath.Join(keg, "lib", base)):
				want = filepath.Join(opt, "lib", base)
			case paths.FileExists(filepath.Join(paths.BrewPrefix(), "lib", base)):
				want = filepath.Join(paths.BrewPrefix(), "lib", base)
			}
			if want != "" && want != lib {
				args = append(args, "-change", lib, want)
			}
		}
		cellar := paths.Cellar() + "/"
		for _, rp := range machoRpaths(file) {
			switch {
			case inBuildDir(rp):
				args = append(args, "-delete_rpath", rp)
			case strings.HasPrefix(rp, cellar):
				rest := strings.SplitN(strings.TrimPrefix(rp, cellar), "/", 3)
				if len(rest) >= 2 {
					want := filepath.Join(paths.OptDir(), rest[0])
					if len(rest) == 3 {
						want = filepath.Join(want, rest[2])
					}
					args = append(args, "-rpath", rp, want)
				}
			}
		}
		if len(args) == 0 {
			return nil
		}
		mode := fi.Mode().Perm()
		_ = os.Chmod(file, mode|0o200)
		defer os.Chmod(file, mode)
		if out, err := exec.Command("install_name_tool", append(args, file)...).CombinedOutput(); err != nil {
			ui.Opoo("Failed changing dylib ID of %s: %s", file, strings.TrimSpace(string(out)))
			return nil
		}
		if runtime.GOARCH == "arm64" {
			// install_name_tool invalidates the signature arm64 requires
			_ = exec.Command("codesign", "--sign", "-", "--force",
				"--preserve-metadata=entitlements,requirements,flags,runtime", file).Run()
		}
		return nil
	})
}

// machoID is a dylib's install name (otool -D), "" for other files.
func machoID(file string) string {
	out, err := exec.Command("otool", "-D", file).Output()
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 2 {
		return ""
	}
	return strings.TrimSpace(lines[len(lines)-1])
}

// machoRpaths are a Mach-O file's LC_RPATH entries.
func machoRpaths(file string) []string {
	out, err := exec.Command("otool", "-l", file).Output()
	if err != nil {
		return nil
	}
	var rps []string
	inRpath := false
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		switch {
		case len(f) >= 2 && f[0] == "cmd":
			inRpath = f[1] == "LC_RPATH"
		case inRpath && len(f) >= 2 && f[0] == "path":
			rps = append(rps, f[1])
			inRpath = false
		}
	}
	return rps
}
