package cli

import (
	"debug/elf"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/mise"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// `brew install path/to/name--version.tag.bottle.tar.gz`
// (Formulary::FromBottleLoader and FormulaInstaller#pour): a local bottle
// is poured by mise-brew itself, since mise installs bottles from the API.

// bottleExtRe is HOMEBREW_BOTTLES_EXTNAME_REGEX.
var bottleExtRe = regexp.MustCompile(`\.([a-z0-9_]+)\.bottle\.(?:(\d+)\.)?tar\.gz$`)

func isLocalBottleArg(a string) bool {
	if !bottleExtRe.MatchString(a) {
		return false
	}
	fi, err := os.Stat(a)
	return err == nil && !fi.IsDir()
}

// bottleKegDir is the `name/version` the bottle unpacks to.
func bottleKegDir(file string) (string, string, error) {
	out, err := exec.Command("tar", "-tzf", file).Output()
	if err != nil {
		return "", "", fmt.Errorf("%s is not a valid bottle: %v", file, err)
	}
	for _, l := range strings.Split(string(out), "\n") {
		parts := strings.Split(strings.TrimPrefix(l, "./"), "/")
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			return parts[0], parts[1], nil
		}
	}
	return "", "", fmt.Errorf("%s is not a valid bottle", file)
}

// relocateFromPlaceholders is Keg#replace_placeholders_with_locations.
// relocateFromPlaceholders is Keg#replace_placeholders_with_locations; it
// returns the ELF files whose longer paths need patchelf, which is missing.
func relocateFromPlaceholders(keg, name string, tab map[string]any) []string {
	prefix := paths.BrewPrefix()
	repl := [][2]string{{prefixPlaceholder, prefix}, {cellarPlaceholder, paths.Cellar()},
		{repositoryPlaceholder, paths.BrewRepository()}, {libraryPlaceholder, hbLibraryDir()},
		{perlPlaceholder, prefix + "/opt/perl/bin/perl"}}
	for _, d := range anyList(tab["runtime_dependencies"]) {
		dm, _ := d.(map[string]any)
		if fn := fmt.Sprint(dm["full_name"]); regexp.MustCompile(`^openjdk(@\d+(\.\d+)*)?$`).MatchString(fn) {
			repl = append(repl, [2]string{javaPlaceholder, prefix + "/opt/" + fn + "/libexec"})
			break
		}
	}
	// linkage (skip_relocation? when the bottle recorded no changed files)
	changed, hasChanged := tab["changed_files"].([]any)
	skipLinkage := hasChanged && len(changed) == 0
	var needPatchelf []string
	if !skipLinkage {
		needPatchelf = relocateLinkageToLocations(keg, name, prefix)
	}
	var files []string
	if hasChanged {
		for _, c := range changed {
			files = append(files, filepath.Join(keg, fmt.Sprint(c)))
		}
	} else {
		files = append(kegTextFiles(keg, name), libtoolFiles(keg)...)
	}
	seen := map[string]bool{}
	for _, f := range files {
		if seen[f] {
			continue
		}
		seen[f] = true
		fi, err := os.Lstat(f)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		s := string(b)
		for _, r := range repl {
			s = strings.ReplaceAll(s, r[0], r[1])
		}
		if s == string(b) {
			continue
		}
		mode := fi.Mode().Perm()
		_ = os.Chmod(f, mode|0o200)
		_ = writeKeepingMode(f, []byte(s))
		_ = os.Chmod(f, mode)
	}
	return needPatchelf
}

// relocateLinkageToLocations is relocate_dynamic_linkage to the prefix. It
// returns the ELF files left alone because their paths grow and patchelf is
// missing.
func relocateLinkageToLocations(keg, name, prefix string) []string {
	if runtime.GOOS == "darwin" {
		cellar := paths.Cellar()
		relocated := func(old string) string {
			switch {
			case strings.HasPrefix(old, cellarPlaceholder):
				return cellar + strings.TrimPrefix(old, cellarPlaceholder)
			case strings.HasPrefix(old, prefixPlaceholder):
				return prefix + strings.TrimPrefix(old, prefixPlaceholder)
			}
			return ""
		}
		for _, file := range kegRegularFiles(keg) {
			if !isBinaryObject(file) {
				continue
			}
			var args []string
			if id := machoID(file); id != "" {
				if n := relocated(id); n != "" {
					args = append(args, "-id", n)
				}
			}
			for _, lib := range machoLinks(file) {
				if n := relocated(lib); n != "" {
					args = append(args, "-change", lib, n)
				}
			}
			for _, rp := range machoRpaths(file) {
				if n := relocated(rp); n != "" {
					args = append(args, "-rpath", rp, n)
				}
			}
			if len(args) == 0 {
				continue
			}
			fi, _ := os.Stat(file)
			_ = os.Chmod(file, fi.Mode().Perm()|0o200)
			if out, err := exec.Command("install_name_tool", append(args, file)...).CombinedOutput(); err != nil {
				ui.Opoo("install_name_tool %s: %s", file, strings.TrimSpace(string(out)))
			} else {
				_ = exec.Command("codesign", "--sign", "-", "--force", "--preserve-metadata=entitlements,requirements,flags,runtime", file).Run()
			}
			_ = os.Chmod(file, fi.Mode().Perm())
		}
		return nil
	}
	if regexp.MustCompile(`^glibc(@\d+(\.\d+)*)?$`).MatchString(name) {
		return nil
	}
	var needPatchelf []string
	seen := map[[2]uint64]bool{}
	for _, file := range kegRegularFiles(keg) {
		if !isELF(file) {
			continue
		}
		fi, err := os.Lstat(file)
		if err != nil {
			continue
		}
		if k := fileDevInode(fi); seen[k] {
			continue
		} else {
			seen[k] = true
		}
		if ef, err := elf.Open(file); err == nil {
			t := ef.Type
			ef.Close()
			if t != elf.ET_DYN && t != elf.ET_EXEC {
				continue
			}
		}
		l, err := readELFLinkage(file)
		if err != nil || !l.dynamic {
			continue
		}
		newRpath := ""
		if l.rpathOff >= 0 {
			var parts []string
			for _, p := range strings.Split(l.rpath, ":") {
				q := strings.Replace(p, prefixPlaceholder, prefix, 1)
				if strings.HasPrefix(q, prefix) || strings.HasPrefix(q, "$ORIGIN") {
					parts = append(parts, q)
				}
			}
			if !contains(parts, prefix+"/lib") {
				parts = append(parts, prefix+"/lib")
			}
			if !gccVersionedRe.MatchString(name) {
				for i, p := range parts {
					parts[i] = regexp.MustCompile(`lib/gcc/\d+$`).ReplaceAllString(p, "lib/gcc/current")
				}
			}
			if r := strings.Join(parts, ":"); r != l.rpath {
				newRpath = r
			}
		}
		newInterp := ""
		if l.interp != "" {
			n := strings.Replace(l.interp, prefixPlaceholder, prefix, 1)
			if f, err := os.Open(prefix + "/lib/ld.so"); err == nil {
				f.Close()
				n = prefix + "/lib/ld.so"
			}
			if n != l.interp {
				newInterp = n
			}
		}
		if newRpath == "" && newInterp == "" {
			continue
		}
		fits := (newInterp == "" || int64(len(newInterp))+1 <= l.interpCap) && (newRpath == "" || int64(len(newRpath))+1 <= l.rpathCap)
		if !fits && patchelfProgram() == "" {
			needPatchelf = append(needPatchelf, file)
			continue
		}
		mode := fi.Mode().Perm()
		_ = os.Chmod(file, mode|0o200)
		if err := patchELF(file, l, newInterp, newRpath); err != nil {
			ui.Opoo("%v", err)
		}
		_ = os.Chmod(file, mode)
	}
	return needPatchelf
}

// installLocalBottle pours a local bottle file.
func installLocalBottle(file string, o Opts) {
	abs, _ := filepath.Abs(file)
	name, ver, err := bottleKegDir(abs)
	if err != nil {
		ui.Odie("%v", err)
	}
	keg := homebrew.KegPath(name, ver)
	if paths.IsDir(keg) && !o.Has("force") {
		ui.Opoo("%s %s is already installed and up-to-date.\nTo reinstall %s, run:\n  brew reinstall %s", name, ver, ver, name)
		return
	}
	f := homebrew.LookupFormula(name)
	// dependencies first (from the formula, as Homebrew loads it for the bottle)
	if f != nil {
		var missing []string
		for _, d := range recursiveDeps(f, depFilter{}) {
			if !homebrew.IsFormulaInstalled(homebrew.BaseName(d)) {
				missing = append(missing, d)
			}
		}
		if len(missing) > 0 {
			ui.Ohai("Installing dependencies for %s: %s", name, strings.Join(missing, ", "))
			if runSelf(append([]string{"install", "--as-dependency"}, missing...)...) != 0 {
				ui.Odie("Failed to install the dependencies of %s.", name)
			}
		}
	}
	if o.Has("dry-run") {
		ui.Ohai("Would pour %s", filepath.Base(abs))
		return
	}
	unlock := homebrew.LockPrefix()
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()
	ui.Ohai("Pouring %s", filepath.Base(abs))
	if err := os.MkdirAll(filepath.Join(paths.Cellar(), name), 0o755); err != nil {
		ui.Odie("%v", err)
	}
	if paths.IsDir(keg) {
		_ = os.RemoveAll(keg)
	}
	if out, err := exec.Command("tar", "-xzf", abs, "-C", paths.Cellar()).CombinedOutput(); err != nil {
		ui.Odie("Failed to pour %s: %s", filepath.Base(abs), strings.TrimSpace(string(out)))
	}
	tabPath := filepath.Join(keg, "INSTALL_RECEIPT.json")
	tab := map[string]any{}
	if b, err := os.ReadFile(tabPath); err == nil {
		_ = json.Unmarshal(b, &tab)
	}
	tab["used_options"], tab["unused_options"] = []any{}, []any{}
	tab["built_as_bottle"], tab["poured_from_bottle"] = true, true
	tab["loaded_from_api"], tab["loaded_from_internal_api"] = false, false
	tab["installed_on_request"] = !o.Has("as-dependency")
	tab["installed_as_dependency"] = o.Has("as-dependency")
	tab["time"] = time.Now().Unix()
	tab["arch"] = map[string]string{"arm64": "arm64", "amd64": "x86_64"}[runtime.GOARCH]
	src, _ := tab["source"].(map[string]any)
	if src == nil {
		src = map[string]any{}
	}
	vs, _ := src["versions"].(map[string]any)
	if vs == nil {
		vs = map[string]any{}
	}
	if f != nil {
		tab["aliases"] = f.Aliases
		vs["stable"] = f.Versions.Stable
		vs["version_scheme"] = f.VersionScheme
		tap := f.Tap
		if tap == "" {
			tap = "homebrew/core"
		}
		tab["tap"] = tap
		src["tap"] = tap
		if homebrew.IsLocalTap(tap) && f.RubySourcePath != "" {
			src["path"] = filepath.Join(homebrew.LocalTapPath(tap), filepath.FromSlash(f.RubySourcePath))
		}
	}
	src["versions"] = vs
	tab["source"] = src
	if b, err := json.MarshalIndent(tab, "", "  "); err == nil {
		_ = os.WriteFile(tabPath, b, 0o644)
	}
	if need := relocateFromPlaceholders(keg, name, tab); len(need) > 0 {
		// growing an ELF run path or interpreter needs patchelf (Homebrew
		// has patchelf.rb built in)
		unlock()
		locked = false
		if runSelf("install", "--as-dependency", "patchelf") != 0 || patchelfProgram() == "" {
			ui.Odie("Relocating %s needs patchelf, which could not be installed.", name)
		}
		unlock = homebrew.LockPrefix()
		locked = true
		relocateLinkageToLocations(keg, name, paths.BrewPrefix())
	}
	relativizePrefixSymlinks(keg)
	if err := relocateBuildPrefixForBottle(keg, f, filepath.Base(abs), tab); err != nil {
		_ = os.RemoveAll(keg)
		ui.Odie("%v", err)
	}
	unlock()
	locked = false

	keyOnly := f != nil && f.KegOnly
	if !keyOnly {
		runSelf("link", "--overwrite", name)
	}
	if f != nil && f.PostInstallDefined {
		runSelf("postinstall", name)
	}
	if mise.RecordEnabled() && !o.Has("no-record") && !o.Has("as-dependency") {
		args := append(append([]string{"bootstrap", "packages", "use"}, mise.ScopeArgs()...), "--no-install", "-y", "brew:"+name)
		if out, err := mise.MiseCombined(args...); err != nil {
			ui.Opoo("Could not record brew:%s in the mise config: %s", name, strings.TrimSpace(string(out)))
		}
	}
	n, size := homebrew.DiskUsage(keg)
	fmt.Printf("%s%s: %s, %s\n", ui.Badge(), keg, ui.Plural(n, "file"), ui.HumanSize(size))
}

// relocateBuildPrefixForBottle is the end of FormulaInstaller#pour: a bottle
// whose cellar is not relocatable gets its build prefix replaced in binaries
// (Keg#relocate_build_prefix).
func relocateBuildPrefixForBottle(keg string, f *homebrew.Formula, file string, tab map[string]any) error {
	m := bottleExtRe.FindStringSubmatch(file)
	if m == nil {
		return nil
	}
	tag := m[1]
	cellar := ""
	if f != nil {
		if bf, ok := f.Bottle.Stable.Files[tag]; ok {
			cellar = bf.Cellar
		}
	}
	if cellar == ":any" || cellar == ":any_skip_relocation" {
		return nil
	}
	if cellar == "" {
		switch {
		case strings.HasSuffix(tag, "_linux"):
			cellar = "/home/linuxbrew/.linuxbrew/Cellar"
		case strings.HasPrefix(tag, "arm64_"):
			cellar = "/opt/homebrew/Cellar"
		default:
			cellar = "/usr/local/Cellar"
		}
	}
	prefix := filepath.Dir(cellar)
	buildCellar := cellar
	if bp, ok := tab["built_prefix"].(string); ok && bp != "" {
		prefix, buildCellar = bp, bp+"/Cellar"
	}
	if buildCellar == paths.Cellar() && prefix == paths.BrewPrefix() {
		return nil
	}
	if os.Getenv("HOMEBREW_NO_RELOCATE_BUILD_PREFIX") != "" {
		return nil
	}
	return relocateBuildPrefix(keg, prefix, paths.BrewPrefix())
}

var cStringRe = regexp.MustCompile(`\A[\t\n\r\P{Cc}]*\z`)

// relocateBuildPrefix is Keg#relocate_build_prefix: the prefix is replaced
// in the NUL-terminated strings of binary files, keeping their length.
func relocateBuildPrefix(keg, oldPrefix, newPrefix string) error {
	if len(newPrefix) > len(oldPrefix) {
		return fmt.Errorf("Cannot relocate build prefix %s to longer prefix %s", oldPrefix, newPrefix)
	}
	re := regexp.MustCompile(regexp.QuoteMeta(oldPrefix) + `(?:[:/]|$)`)
	seen := map[[2]uint64]bool{}
	for _, file := range kegRegularFiles(keg) {
		fi, err := os.Lstat(file)
		if err != nil {
			continue
		}
		if k := fileDevInode(fi); seen[k] {
			continue
		} else {
			seen[k] = true
		}
		if !binaryFile(file) || textExecutable(file) {
			continue
		}
		b, err := os.ReadFile(file)
		if err != nil || !strings.Contains(string(b), oldPrefix) {
			continue
		}
		parts := strings.Split(string(b), "\x00")
		changed := false
		for i, p := range parts {
			if !strings.Contains(p, oldPrefix) || len(p) > 16384 || !utf8Valid(p) || !cStringRe.MatchString(p) {
				continue
			}
			padded := re.ReplaceAllStringFunc(p, func(m string) string {
				tail := strings.TrimPrefix(m, oldPrefix)
				return newPrefix + strings.Repeat("/", len(oldPrefix)-len(newPrefix)) + tail
			})
			if strings.Contains(padded, oldPrefix) {
				r := strings.ReplaceAll(p, oldPrefix, newPrefix)
				padded = r + strings.Repeat("\x00", len(p)-len(r))
			}
			if padded != p {
				parts[i], changed = padded, true
			}
		}
		if !changed {
			continue
		}
		out := strings.Join(parts, "\x00")
		if len(out) != len(b) {
			return fmt.Errorf("Patching failed!  Original and patched binary sizes do not match.\nOriginal size: %d\nPatched size: %d", len(b), len(out))
		}
		mode := fi.Mode().Perm()
		_ = os.Chmod(file, mode|0o200)
		_ = writeKeepingMode(file, []byte(out))
		_ = os.Chmod(file, mode)
		if runtime.GOOS == "darwin" {
			_ = exec.Command("codesign", "--sign", "-", "--force", "--preserve-metadata=entitlements,requirements,flags,runtime", file).Run()
		}
	}
	return nil
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "\uFFFD") == s }
