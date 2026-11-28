package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/mise"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/sandbox"
	"github.com/rubnogueira/mise-brew/internal/ui"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// Building from source (`install --build-from-source`, `--HEAD`), `brew
// test` and `brew postinstall`: the formula's own Ruby code runs on
// mise-brew's interpreter (brewfile.RunFormula); mise installs the
// dependencies as bottles, and the keg mise-brew builds is then declared in
// mise config like any other formula.

// buildOptions are the install flags that shape a source build.
type buildOptions struct {
	head, keepTmp, ignoreDeps, includeTest, skipPostInstall, interactive, git, asDep, force bool
	buildBottle, debugSymbols, skipLink                                                     bool
	bottleArch, cc                                                                          string
	source                                                                                  string // the formula file to build, when not the tap's current one
}

// prefetchedEnv tells a sandboxed phase that its downloads are cached.
const prefetchedEnv = "MISEBREW_FETCHED"

func buildOptionsFrom(o Opts) buildOptions {
	return buildOptions{
		head: o.Has("HEAD"), keepTmp: o.Has("keep-tmp"), ignoreDeps: o.Has("ignore-dependencies"),
		includeTest: o.Has("include-test"), skipPostInstall: o.Has("skip-post-install"),
		interactive: o.Has("interactive"), git: o.Has("git"), asDep: o.Has("as-dependency"), force: o.Has("force"),
		buildBottle: o.Has("build-bottle"), debugSymbols: o.Has("debug-symbols"), bottleArch: optVal(o, "bottle-arch"), cc: optVal(o, "cc"), skipLink: o.Has("skip-link"),
	}
}

// wantsSourceBuild reports whether the command line asks to compile.
func wantsSourceBuild(o Opts) bool {
	return o.Has("build-from-source") || o.Has("HEAD") || o.Has("interactive") || o.Has("build-bottle") ||
		envSet("HOMEBREW_BUILD_FROM_SOURCE")
}

// formulaSource is the formula's Ruby file on disk.
func formulaSource(f *homebrew.Formula) (string, error) {
	if f.RubySourcePath == "" {
		return "", fmt.Errorf("%s: its Ruby source is not available, so it can't be built from source", f.Name)
	}
	return localSource(formulaSourceRef(f)), nil
}

func formulaSourceRef(f *homebrew.Formula) sourceRef {
	name := f.Name
	if !homebrew.FormulaFromCore(f) {
		name = f.Tap + "/" + f.Name
	}
	return sourceFor(name, Opts{flags: map[string]string{"formula": ""}})
}

func formulaOptions(f *homebrew.Formula, src string) brewfile.FormulaOptions {
	tap := f.Tap
	if tap == "" {
		tap = "homebrew/core"
	}
	return brewfile.FormulaOptions{
		Name: f.Name, FullName: homebrew.QualifiedFormulaName(f), Tap: tap, Path: src,
		Prefix: paths.BrewPrefix(), Cellar: paths.Cellar(), Repository: paths.BrewRepository(),
		Cache: paths.MiseBrewCacheDir(),
		FormulaVersion: func(name string) string {
			n := homebrew.BaseName(name)
			if v := homebrew.CurrentVersion(n); v != "" {
				return strings.SplitN(v, "_", 2)[0]
			}
			if g := homebrew.LookupFormula(name); g != nil {
				return g.Versions.Stable
			}
			return ""
		},
	}
}

// buildTemp is HOMEBREW_TEMP.
func buildTemp() string {
	if v := os.Getenv("HOMEBREW_TEMP"); v != "" {
		return v
	}
	if runtime.GOOS == "darwin" {
		return "/private/tmp"
	}
	return os.TempDir()
}

// buildDependencies are what building f needs installed: its runtime
// dependencies and its build dependencies with theirs (Homebrew does not
// build dependencies' build dependencies).
func buildDependencies(f *homebrew.Formula, test, head bool) []string {
	var out []string
	seen := map[string]bool{}
	add := func(d string) {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	direct := directDeps(homebrew.QualifiedFormulaName(f), depFilter{build: true, test: test})
	if head && f.HeadDependencies != nil {
		// the head spec's own dependencies (`head do depends_on ... end`)
		hd := f.HeadDependencies
		extra := append(append([]string(nil), hd.BuildDependencies...), hd.Dependencies...)
		if test {
			extra = append(extra, hd.TestDependencies...)
		}
		for _, d := range extra {
			direct = append(direct, tapDepName(f, d))
		}
	}
	for _, d := range dedupe(direct) {
		if g := homebrew.LookupFormula(d); g != nil {
			for _, dd := range recursiveDeps(g, depFilter{}) {
				add(dd)
			}
		}
		add(d)
	}
	return out
}

// installBuildDependencies installs missing dependencies, as dependencies
// (not on request): mise pours the ones with a bottle for this machine,
// mise-brew builds the others.
func installBuildDependencies(f *homebrew.Formula, bo buildOptions) {
	if bo.ignoreDeps {
		return
	}
	var missing []string
	for _, d := range buildDependencies(f, bo.includeTest, bo.head) {
		if !depInstalled(d) {
			missing = append(missing, d)
		}
	}
	if len(missing) == 0 {
		return
	}
	names := make([]string, len(missing))
	for i, d := range missing {
		names[i] = homebrew.BaseName(d)
	}
	ui.Ohai("Installing dependencies for %s: %s", homebrew.QualifiedFormulaName(f), strings.Join(names, ", "))
	installDependencies(missing, bo)
}

// unsatisfiedRequirements are Homebrew's messages for the requirements of
// f this machine does not meet (depends_on :macos, :linux, arch:, xcode:).
func unsatisfiedRequirements(f *homebrew.Formula, head bool) []string {
	mac := runtime.GOOS == "darwin"
	var msgs []string
	spec := map[bool]string{true: "head", false: "stable"}[head]
	for _, r := range f.Requirements {
		if len(r.Specs) > 0 && !slices.Contains(r.Specs, spec) {
			continue // the other spec's (`head do depends_on :macos end`)
		}
		v := ""
		if r.Version != nil {
			v = *r.Version
		}
		switch r.Name {
		case "macos":
			switch {
			case !mac && v == "":
				msgs = append(msgs, "macOS is required for this software.")
			case !mac:
				msgs = append(msgs, fmt.Sprintf("macOS %s or newer is required for this software.", homebrew.MacosPrettyName(homebrew.MacosMajorFor(v))))
			case v != "" && homebrew.CurrentMacOSMajor() < homebrew.MacosMajorFor(v):
				msgs = append(msgs, fmt.Sprintf("macOS %s or newer is required for this software.", homebrew.MacosPrettyName(homebrew.MacosMajorFor(v))))
			}
		case "maximum_macos":
			if mac && v != "" && homebrew.CurrentMacOSMajor() > homebrew.MacosMajorFor(v) {
				msgs = append(msgs, fmt.Sprintf("macOS %s or older is required for this software.", homebrew.MacosPrettyName(homebrew.MacosMajorFor(v))))
			}
		case "linux":
			if mac {
				msgs = append(msgs, "Linux is required for this software.")
			}
		case "arch":
			arch := map[string]string{"amd64": "x86_64", "arm64": "arm64"}[runtime.GOARCH]
			if v != "" && v != arch && !(v == "arm" && arch == "arm64") && !(v == "intel" && arch == "x86_64") {
				msgs = append(msgs, fmt.Sprintf("The %s architecture is required for this software.", v))
			}
		case "xcode":
			if mac && !xcodeInstalled(v) {
				ver := ""
				if v != "" {
					ver = " " + v
				}
				msgs = append(msgs, fmt.Sprintf("A full installation of Xcode.app%s is required to compile\nthis software. Installing just the Command Line Tools is not sufficient.", ver))
			}
		}
	}
	return msgs
}

// xcodeInstalled reports whether Xcode.app (at least version min) is there.
func xcodeInstalled(min string) bool {
	out, err := exec.Command("xcodebuild", "-version").Output()
	if err != nil {
		return false
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 || fields[0] != "Xcode" {
		return false
	}
	return min == "" || version.Compare(fields[1], min) >= 0
}

// hasBottle reports whether mise has a bottle of f to pour on this machine.
func hasBottle(f *homebrew.Formula) bool {
	_, _, _, ok := bottleFileFor(f)
	return ok
}

// installDependencies installs formulae (in dependency order) as
// dependencies: runs of ones with bottles are poured by mise together,
// each one without a bottle is built from source after what it needs.
func installDependencies(deps []string, bo buildOptions) {
	var batch []string
	flush := func() {
		if len(batch) == 0 {
			return
		}
		keys := make([]string, len(batch))
		for i, d := range batch {
			keys[i] = "brew:" + d
		}
		if code := runMiseBrewStyle(&miseRun{}, append([]string{"bootstrap", "packages", "apply", "-y"}, keys...)...); code != 0 {
			ui.Exit(code)
		}
		for _, d := range batch {
			if n := homebrew.BaseName(d); homebrew.IsFormulaInstalled(n) {
				setOnRequest(n, false)
			}
		}
		batch = nil
	}
	dep := buildOptions{asDep: true, keepTmp: bo.keepTmp}
	for _, d := range deps {
		if depInstalled(d) {
			continue
		}
		g := homebrew.LookupFormula(d)
		if g == nil || hasBottle(g) {
			batch = append(batch, d)
			continue
		}
		flush()
		if _, ok := buildFormula(g, dep); !ok {
			ui.Exit(1)
		}
	}
	flush()
}

// prepareBottlelessDependencies builds, from source, the dependencies of
// formulae mise is about to pour that have no bottle for this machine
// (mise would build those with Ruby), along with what they need.
func prepareBottlelessDependencies(fs []*homebrew.Formula) {
	var order []string
	seen := map[string]bool{}
	needed := false
	for _, f := range fs {
		for _, d := range recursiveDeps(f, depFilter{}) {
			if seen[d] || depInstalled(d) {
				continue
			}
			seen[d] = true
			order = append(order, d)
			if g := homebrew.LookupFormula(d); g != nil && !hasBottle(g) {
				needed = true
			}
		}
	}
	if needed {
		installDependencies(order, buildOptions{})
	}
}

// sourceBuildEnv is the environment formula code runs commands with:
// superenv's (or stdenv's, for tests), on top of the few variables
// Homebrew keeps from the user's environment.
func sourceBuildEnv(f *homebrew.Formula, bo buildOptions, pol brewfile.FormulaRunResult) []string {
	if os.Getenv("HOMEBREW_ENV") == "std" {
		// the Stdenv, as `--env=std` asks
		env := baseBuildEnv()
		pairs := buildEnv([]string{homebrew.QualifiedFormulaName(f)}, true)
		var bins []string
		for _, d := range buildDependencies(f, true, true) {
			if b := filepath.Join(paths.OptDir(), homebrew.BaseName(d), "bin"); paths.IsDir(b) {
				bins = append(bins, b)
			}
		}
		for i, p := range pairs {
			if p[0] == "PATH" && len(bins) > 0 {
				pairs[i][1] = strings.Join(bins, ":") + ":" + p[1]
			}
		}
		if runtime.GOOS == "linux" {
			pairs = append(pairs, linuxRpathEnv(f, bo.head)...)
		}
		return mergeEnv(env, pairs)
	}
	cc := selectCompiler(f, pol.CompilerFailures, bo.cc, false)
	pairs := homebrewSuperenv(superenvOptions{formula: f, deps: expandBuildDeps(f, bo.head), compiler: cc,
		buildBottle: bo.buildBottle, bottleArch: bo.bottleArch, debugSymbols: bo.debugSymbols, head: bo.head})
	return mergeEnv(baseBuildEnv(), pairs)
}

func envValue(env []string, k string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], k+"="); ok {
			return v
		}
	}
	return ""
}

// formulaRun is a brewfile.FormulaRun with mise-brew's downloads and
// unpacking.
func formulaRun(f *homebrew.Formula, phase string, bo buildOptions, env []string) brewfile.FormulaRun {
	logs := filepath.Join(logsDir(), f.Name)
	if runtime.GOOS != "darwin" {
		logs = filepath.Join(paths.HomeDir(), ".cache", "Homebrew", "Logs", f.Name)
	}
	if v := os.Getenv("HOMEBREW_LOGS"); v != "" {
		logs = filepath.Join(v, f.Name)
	}
	run := brewfile.FormulaRun{
		Phase: phase, Head: bo.head, Env: env, Verbose: ui.Verbose || ui.Debug, KeepTmp: bo.keepTmp,
		BuildBottle: bo.buildBottle, BottleArch: bo.bottleArch, DebugSymbols: bo.debugSymbols,
		Temp: buildTemp(), LogDir: logs, LibraryPath: filepath.Join(paths.MiseBrewCacheDir(), "Library", "Homebrew"), ShimsPath: shimsDir(),
		Fetch:   func(r brewfile.FetchRequest) (string, error) { return fetchResource(f.Name, r) },
		Extract: extractDownload,
		Lookup: func(name string) string {
			g := homebrew.LookupFormula(name)
			if g == nil {
				return ""
			}
			b, err := json.Marshal(homebrew.FormulaMapFor(g))
			if err != nil {
				return ""
			}
			return string(b)
		},
		FormulaNames: homebrew.FormulaAPI.Names,
	}
	if f.RubySourcePath != "" {
		// the tap's other files (local patches, files the formula
		// requires) are fetched next to the formula as they are needed
		src := formulaSourceRef(f)
		run.TapPath = sourceTree(src)
		run.TapFile = func(rel string) (string, error) {
			return fetchSourceFile(sourceRef{src.owner, src.repo, filepath.ToSlash(rel), src.ref})
		}
	}
	return run
}

// --- downloads ----------------------------------------------------------------

func sourceCacheDir() string { return filepath.Join(paths.MiseBrewCacheDir(), "downloads") }

func urlBasename(u string) string {
	u, _, _ = strings.Cut(u, "?")
	u, _, _ = strings.Cut(u, "#")
	return filepath.Base(u)
}

// fetchResource downloads (or checks out) one of a formula's resources into
// the cache, the way Homebrew's download strategies do.
func fetchResource(formula string, r brewfile.FetchRequest) (string, error) {
	u := r.URL
	if p, ok := strings.CutPrefix(u, "file://"); ok {
		return p, nil
	}
	using := r.Using
	if using == "" {
		switch {
		case strings.HasSuffix(u, ".git"), strings.HasPrefix(u, "git://"), strings.HasPrefix(u, "git+"):
			using = "git"
		case strings.HasPrefix(u, "svn+"), strings.HasPrefix(u, "svn://"):
			using = "svn"
		case strings.HasPrefix(u, "hg+"):
			using = "hg"
		case strings.HasPrefix(u, "fossil+"):
			using = "fossil"
		case strings.HasPrefix(u, "bzr+"):
			using = "bzr"
		case strings.HasPrefix(u, "cvs://"):
			using = "cvs"
		}
	}
	name := r.Name
	if name == "" || name == formula {
		name = formula
	} else {
		name = formula + "--" + name
	}
	if !homebrew.ValidName(strings.ReplaceAll(name, "--", "-")) {
		return "", fmt.Errorf("refusing to cache %q", name)
	}
	if os.Getenv(prefetchedEnv) != "" {
		// a sandboxed build after `brew` fetched everything: what is cached
		// is used as it is, without network access or writes to the cache
		cached := downloadCachePath(u, name)
		switch using {
		case "git":
			cached = filepath.Join(sourceCacheDir(), name+"--git")
		case "svn", "hg", "fossil", "bzr", "cvs":
			cached = filepath.Join(sourceCacheDir(), name+"--"+using)
		}
		if paths.FileExists(cached) {
			return cached, nil
		}
	}
	switch using {
	case "git":
		return gitCheckout(name, r)
	case "svn", "hg", "fossil", "bzr", "cvs":
		return vcsCheckout(using, name, r)
	}
	dst := downloadCachePath(u, name)
	if paths.FileExists(dst) && os.Getenv("MISEBREW_FETCH_FORCE") == "" && (r.SHA256 == "" || strings.EqualFold(fileSHA(dst), r.SHA256)) {
		return dst, nil
	}
	if r.SHA256 == "" {
		ui.Opoo("Cannot verify integrity of '%s': no checksum is defined for it.", filepath.Base(dst))
	}
	var err error
	for _, try := range append([]string{u}, r.Mirrors...) {
		ui.Ohai("Downloading %s", try)
		if err = download(try, dst, r.SHA256, false); err == nil {
			return dst, nil
		}
		ui.Opoo("%v", err)
	}
	return "", err
}

func runBuildTool(dir string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if ui.Verbose {
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out.String())
	}
	return nil
}

// gitCheckout is GitDownloadStrategy: a clone in the cache, at the tag,
// revision or branch the formula names (or the default branch for HEAD).
func gitCheckout(name string, r brewfile.FetchRequest) (string, error) {
	u := strings.TrimPrefix(r.URL, "git+")
	if strings.HasPrefix(u, "-") {
		return "", fmt.Errorf("refusing to clone %q", u)
	}
	dir := filepath.Join(sourceCacheDir(), name+"--git")
	tag, rev, branch := r.Specs["tag"], r.Specs["revision"], r.Specs["branch"]
	if !paths.IsDir(filepath.Join(dir, ".git")) {
		_ = os.RemoveAll(dir)
		ui.Ohai("Cloning %s", u)
		args := []string{"clone", "--recurse-submodules"}
		switch {
		case tag != "" && rev == "":
			args = append(args, "--depth", "1", "--branch", tag)
		case branch != "":
			args = append(args, "--branch", branch)
		}
		if err := runBuildTool("", "git", append(args, "--", u, dir)...); err != nil {
			return "", err
		}
	} else {
		ui.Ohai("Updating %s", dir)
		args := []string{"fetch", "--tags", "--force", "origin"}
		if err := runBuildTool(dir, "git", args...); err != nil {
			return "", err
		}
	}
	var ref string
	switch {
	case rev != "":
		ref = rev
		if runBuildTool(dir, "git", "cat-file", "-e", rev+"^{commit}") != nil {
			if err := runBuildTool(dir, "git", "fetch", "origin", rev); err != nil {
				return "", err
			}
		}
	case tag != "":
		ref = "refs/tags/" + tag
	case branch != "":
		ref = "origin/" + branch
	default:
		ref = "origin/HEAD"
		if runBuildTool(dir, "git", "rev-parse", "--verify", "-q", ref) != nil {
			ref = "FETCH_HEAD"
		}
	}
	if err := runBuildTool(dir, "git", "checkout", "-f", "-q", "--detach", ref); err != nil {
		if tag != "" { // a shallow clone of the tag
			if err2 := runBuildTool(dir, "git", "checkout", "-f", "-q", "--detach", "FETCH_HEAD"); err2 != nil {
				return "", err
			}
		} else {
			return "", err
		}
	}
	if err := runBuildTool(dir, "git", "submodule", "update", "--init", "--recursive", "-q"); err != nil {
		return "", err
	}
	if rev != "" && tag != "" {
		if out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output(); err == nil &&
			!strings.HasPrefix(strings.TrimSpace(string(out)), rev) {
			return "", fmt.Errorf("%s: tag %s is at %s, not the formula's revision %s", name, tag, strings.TrimSpace(string(out)), rev)
		}
	}
	return dir, nil
}

// vcsCheckout covers the other version-control download strategies with
// their own command-line tools.
func vcsCheckout(using, name string, r brewfile.FetchRequest) (string, error) {
	u := r.URL
	for _, p := range []string{"svn+", "hg+", "fossil+", "bzr+"} {
		u = strings.TrimPrefix(u, p)
	}
	if strings.HasPrefix(u, "-") {
		return "", fmt.Errorf("refusing to check out %q", u)
	}
	dir := filepath.Join(sourceCacheDir(), name+"--"+using)
	_ = os.RemoveAll(dir)
	ui.Ohai("Checking out %s", u)
	var err error
	switch using {
	case "svn":
		args := []string{"checkout", "--quiet"}
		if rev := r.Specs["revision"]; rev != "" {
			args = append(args, "-r", rev)
		}
		err = runBuildTool("", "svn", append(args, "--", u, dir)...)
	case "hg":
		args := []string{"clone"}
		if rev := firstNonEmpty(r.Specs["revision"], r.Specs["tag"], r.Specs["branch"]); rev != "" {
			args = append(args, "-u", rev)
		}
		err = runBuildTool("", "hg", append(args, "--", u, dir)...)
	case "bzr":
		err = runBuildTool("", "bzr", "branch", "--", u, dir)
	case "fossil":
		if err = os.MkdirAll(dir, 0o755); err == nil {
			repo := dir + ".fossil"
			_ = os.Remove(repo)
			if err = runBuildTool("", "fossil", "clone", u, repo); err == nil {
				args := []string{"open", repo}
				if rev := firstNonEmpty(r.Specs["revision"], r.Specs["tag"]); rev != "" {
					args = append(args, rev)
				}
				err = runBuildTool(dir, "fossil", args...)
			}
		}
	case "cvs":
		mod := r.Specs["module"]
		root := strings.TrimPrefix(u, "cvs://")
		if mod == "" {
			root, mod, _ = strings.Cut(root, ":")
		}
		if err = os.MkdirAll(dir, 0o755); err == nil {
			err = runBuildTool(dir, "cvs", "-d", root, "checkout", "-d", ".", mod)
		}
	}
	return dir, err
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// unpack strategies by extension (UnpackStrategy.from_extension), and the
// ones that only copy the file (Uncompressed, Jar, fonts, ...).
var unpackByExt = map[string]string{
	".tar": "tar", ".tbz": "tar", ".tbz2": "tar", ".tar.bz2": "tar", ".tgz": "tar", ".tar.gz": "tar",
	".tlzma": "tar", ".tar.lzma": "tar", ".txz": "tar", ".tar.xz": "tar", ".tar.zst": "tar", ".crate": "tar",
	".tar.lz": "tar", ".tar.Z": "tar", ".pax": "tar", ".cpio.gz": "cpio",
	".gz": "gzip", ".lzma": "lzma", ".xz": "xz", ".zst": "zstd", ".lz": "lzip", ".bz2": "bzip2", ".Z": "compress",
	".zip": "zip", ".docx": "zip", ".pptx": "zip", ".xlsx": "zip",
	".7z": "7z", ".rar": "rar", ".lha": "lha", ".lzh": "lha", ".xar": "xar", ".pkg": "pkg", ".mpkg": "pkg",
	".dmg": "dmg", ".sit": "unar", ".cab": "cab",
	".jar": "copy", ".apk": "copy", ".air": "copy", ".rock": "copy", ".ttf": "copy", ".ttc": "copy", ".otf": "copy",
}

func unpackByMagic(file string) string {
	f, err := os.Open(file)
	if err != nil {
		return "copy"
	}
	defer f.Close()
	b := make([]byte, 512)
	n, _ := io.ReadFull(f, b)
	b = b[:n]
	switch {
	case n > 262 && string(b[257:262]) == "ustar":
		return "tar"
	case bytes.HasPrefix(b, []byte{0x1f, 0x8b}):
		return "gzip"
	case bytes.HasPrefix(b, []byte("BZh")):
		return "bzip2"
	case bytes.HasPrefix(b, []byte{0xfd, '7', 'z', 'X', 'Z', 0}):
		return "xz"
	case bytes.HasPrefix(b, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return "zstd"
	case bytes.HasPrefix(b, []byte("LZIP")):
		return "lzip"
	case bytes.HasPrefix(b, []byte("PK\x03\x04")), bytes.HasPrefix(b, []byte("PK\x05\x06")):
		return "zip"
	case bytes.HasPrefix(b, []byte("7z\xbc\xaf\x27\x1c")):
		return "7z"
	case bytes.HasPrefix(b, []byte("xar!")):
		return "xar"
	case bytes.HasPrefix(b, []byte("Rar!")):
		return "rar"
	case bytes.HasPrefix(b, []byte{0x1f, 0x9d}):
		return "compress"
	}
	return "copy"
}

// extractDownload is UnpackStrategy#extract_nestedly: unpack file into dir
// (a directory, i.e. a checkout, is copied), extracting again when the
// result is a single archive file.
func extractDownload(file, dir, basename string) error {
	if basename == "" {
		basename = filepath.Base(file)
	}
	if paths.IsDir(file) {
		return runBuildTool("", "cp", "-pR", file+"/.", dir)
	}
	tmp, err := os.MkdirTemp(buildTemp(), "homebrew-unpack-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	kind := "copy"
	if ext := version.Extname(basename); ext != "" {
		if k, ok := unpackByExt[ext]; ok {
			kind = k
		}
	} else {
		kind = unpackByMagic(file)
	}
	stem := strings.TrimSuffix(basename, filepath.Ext(basename))
	pipe := func(name string, args ...string) error {
		out, err := os.Create(filepath.Join(tmp, stem))
		if err != nil {
			return err
		}
		defer out.Close()
		cmd := exec.Command(name, append(args, file)...)
		cmd.Stdout = out
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s: %v\n%s", name, err, stderr.String())
		}
		return nil
	}
	switch kind {
	case "tar":
		err = runBuildTool("", "tar", "-xof", file, "-C", tmp)
	case "cpio":
		err = runBuildTool(tmp, "/bin/sh", "-c", `gzip -dc "$1" | cpio -idm`, "cpio", file)
	case "gzip", "compress":
		err = pipe("gzip", "-dc")
	case "bzip2":
		err = pipe("bzip2", "-dc")
	case "xz":
		err = pipe("xz", "-dc")
	case "lzma":
		err = pipe("xz", "--format=lzma", "-dc")
	case "zstd":
		err = pipe("zstd", "-dcq")
	case "lzip":
		err = pipe("lzip", "-dc")
	case "zip":
		cmd := exec.Command("unzip", "-qq", "-o", file, "-d", tmp)
		cmd.Env = append(os.Environ(), "TZ=UTC")
		if out, e := cmd.CombinedOutput(); e != nil {
			err = fmt.Errorf("unzip %s: %v\n%s", file, e, out)
		}
		_ = os.RemoveAll(filepath.Join(tmp, "__MACOSX"))
	case "7z":
		tool := "7zr"
		if _, e := exec.LookPath(tool); e != nil {
			tool = "7z"
		}
		err = runBuildTool("", tool, "x", "-y", "-bd", "-bso0", file, "-o"+tmp)
	case "rar":
		err = runBuildTool(tmp, "unrar", "x", "-inul", file)
	case "lha":
		err = runBuildTool(tmp, "lha", "xq2w="+tmp, file)
	case "xar":
		err = runBuildTool("", "xar", "-x", "-f", file, "-C", tmp)
	case "pkg":
		_ = os.Remove(tmp)
		err = runBuildTool("", "pkgutil", "--expand-full", file, tmp)
	case "unar", "cab":
		err = runBuildTool("", "unar", "-force-overwrite", "-quiet", "-no-directory", file, "-output-directory", tmp)
	case "dmg":
		err = extractDMG(file, tmp)
	default:
		err = copyPath(file, filepath.Join(tmp, basename))
	}
	if err != nil {
		return err
	}
	entries, _ := os.ReadDir(tmp)
	if kind != "copy" && len(entries) == 1 && entries[0].Type().IsRegular() {
		return extractDownload(filepath.Join(tmp, entries[0].Name()), dir, entries[0].Name())
	}
	for _, e := range entries {
		if err := os.Rename(filepath.Join(tmp, e.Name()), filepath.Join(dir, e.Name())); err != nil {
			if err := runBuildTool("", "cp", "-pR", filepath.Join(tmp, e.Name()), dir); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyPath(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, _ := in.Stat()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm()|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func extractDMG(file, dir string) error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("%s: disk images can only be unpacked on macOS", filepath.Base(file))
	}
	mount, err := os.MkdirTemp(buildTemp(), "dmg-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(mount)
	if err := runBuildTool("", "hdiutil", "attach", "-plist", "-nobrowse", "-readonly", "-noidme", "-mountpoint", mount, file); err != nil {
		return err
	}
	defer func() { _ = runBuildTool("", "hdiutil", "detach", "-force", mount) }()
	return runBuildTool("", "ditto", mount, dir)
}

// --- the phases ---------------------------------------------------------------

// reportFormulaError prints a formula failure the way Homebrew does.
func reportFormulaError(f *homebrew.Formula, what string, err error) {
	var fe *brewfile.FormulaError
	if errors.As(err, &fe) {
		ui.Onoe("%s: %s", homebrew.QualifiedFormulaName(f), fe.Error())
		if ui.Debug {
			fmt.Fprintf(os.Stderr, "  at %s\n", fe.Where)
		}
	} else {
		ui.Onoe("%s: %v", homebrew.QualifiedFormulaName(f), err)
	}
	if what != "" {
		fmt.Fprintf(os.Stderr, "%s\n", what)
	}
}

// buildFormula builds f from source into the Cellar, links it, writes its
// receipt and runs its post-install steps. It returns the keg version.
func buildFormula(f *homebrew.Formula, bo buildOptions) (string, bool) {
	if err := checkPathParts(f.Name, f.Versions.Stable); err != nil {
		ui.Onoe("%v", err)
		return "", false
	}
	if bo.head && f.URLs.Head.URL == "" {
		ui.Onoe("No head is defined for %s", f.Name)
		return "", false
	}
	if !bo.head && f.URLs.Stable.URL == "" {
		ui.Onoe("%s has no stable download, so it can't be built from source", f.Name)
		return "", false
	}
	if msgs := unsatisfiedRequirements(f, bo.head); len(msgs) > 0 {
		for _, m := range msgs {
			fmt.Fprintf(os.Stderr, "%s: %s\n", f.Name, m)
		}
		if len(msgs) == 1 {
			ui.Onoe("An unsatisfied requirement failed this build.")
		} else {
			ui.Onoe("Unsatisfied requirements failed this build.")
		}
		return "", false
	}
	src := bo.source
	if src == "" {
		var err error
		if src, err = formulaSource(f); err != nil {
			ui.Onoe("%v", err)
			return "", false
		}
	}
	data, err := os.ReadFile(src)
	if err != nil {
		ui.Onoe("%v", err)
		return "", false
	}
	installBuildDependencies(f, bo)
	if !bo.interactive {
		ui.Ohai("Building %s from source", homebrew.QualifiedFormulaName(f))
	}
	started := time.Now()
	keg := filepath.Join(paths.Cellar(), f.Name, f.PkgVersion())
	// a keg being rebuilt is set aside, and put back if the build fails
	// (restoreReinstallBackup also does that after an interruption)
	backup := ""
	if !bo.head && paths.FileExists(keg) {
		if !bo.force {
			ui.Onoe("%s is already installed at %s; use `brew reinstall --build-from-source %s`", f.Name, keg, f.Name)
			return "", false
		}
		backup = filepath.Join(reinstallBackup(f.Name), f.PkgVersion())
		_ = os.RemoveAll(backup)
		if err := os.MkdirAll(filepath.Dir(backup), 0o755); err != nil {
			ui.Onoe("%v", err)
			return "", false
		}
		if err := os.Rename(keg, backup); err != nil {
			ui.Onoe("%v", err)
			return "", false
		}
	}
	defer func() {
		if backup == "" {
			return
		}
		if !paths.IsDir(keg) { // the build failed: the previous keg comes back
			_ = os.MkdirAll(filepath.Dir(keg), 0o755) // the rack may have been removed with the failed keg
			if err := os.Rename(backup, keg); err != nil {
				ui.Onoe("could not restore %s from %s: %v", keg, backup, err)
				return
			}
		}
		_ = os.RemoveAll(reinstallBackup(f.Name))
	}()
	pol := formulaPolicy(f, data, src, bo)
	run := formulaRun(f, "install", bo, sourceBuildEnv(f, bo, pol))
	var etcVarBefore map[string]bool
	if bo.buildBottle {
		etcVarBefore = etcVarFiles()
	}
	if bo.interactive {
		// a shell in the patched source; whatever it puts in the prefix is
		// installed, as Homebrew does
		run.Phase, run.Git = "interactive", bo.git
	}
	res, err := buildPhases(f, data, src, run, bo, pol)
	if err == nil && bo.interactive {
		if entries, _ := os.ReadDir(res.Prefix); len(entries) == 0 {
			_ = os.Remove(res.Prefix)
			err = errors.New("Empty installation")
		}
	}
	if err != nil {
		reportFormulaError(f, "", err)
		if res.Prefix == "" {
			res.Prefix = keg
		}
		if bo.head {
			// the HEAD keg's name is only known once the clone exists
			for _, v := range homebrew.KegVersions(f.Name) {
				if strings.HasPrefix(v, "HEAD") && !paths.FileExists(filepath.Join(paths.Cellar(), f.Name, v, "INSTALL_RECEIPT.json")) {
					_ = os.RemoveAll(filepath.Join(paths.Cellar(), f.Name, v))
				}
			}
		}
		if !paths.FileExists(filepath.Join(res.Prefix, "INSTALL_RECEIPT.json")) {
			_ = os.RemoveAll(res.Prefix)
		}
		_ = os.Remove(filepath.Join(paths.Cellar(), f.Name)) // the rack, if empty
		if logs := run.LogDir; paths.IsDir(logs) {
			fmt.Fprintf(os.Stderr, "Logs:\n  %s\n", logs)
		}
		return "", false
	}
	v := res.Version
	keg = filepath.Join(paths.Cellar(), f.Name, v)
	fixDynamicLinkage(f.Name, keg)
	writeSourceReceipt(f, keg, v, bo, res)
	finishSourceKeg(f, keg, data, pol, bo)
	func() {
		defer homebrew.LockPrefix()()
		if err := homebrew.SetOptLink(f.Name, v); err != nil {
			ui.Opoo("could not create the opt link: %v", err)
		}
		if bo.skipLink {
			if !ui.Quiet {
				ui.Ohai("Skipping 'link' on request")
				fmt.Printf("You can run it manually using:\n  brew link %s\n", homebrew.QualifiedFormulaName(f))
			}
		} else if !f.KegOnly {
			if old := homebrew.LinkedVersion(f.Name); old != "" && old != v {
				homebrew.UnlinkKeg(f.Name, old, false)
			}
			if _, conflicts, err := homebrew.LinkKeg(f.Name, v, false, false); err != nil || len(conflicts) > 0 {
				ui.Opoo("The `brew link` step did not complete successfully; run `brew link --overwrite %s`.", f.Name)
			}
		}
	}()
	switch {
	case bo.buildBottle || bo.skipPostInstall:
		if !ui.Quiet {
			if bo.buildBottle {
				ui.Ohai("Not running 'post_install' as we're building a bottle")
			} else {
				ui.Ohai("Skipping 'post_install' on request")
			}
			fmt.Printf("You can run it manually using:\n  brew postinstall %s\n", homebrew.QualifiedFormulaName(f))
		}
	default:
		runPostInstall(f, v, data, src, bo)
	}
	if bo.buildBottle {
		buildBottlePostinstall(keg, etcVarBefore)
	}
	if bo.debugSymbols {
		prepareDebugSymbols(keg)
	}
	n, size := homebrew.DiskUsage(keg)
	summary := fmt.Sprintf("%s%s: %s, %s", ui.Badge(), keg, ui.Plural(n, "file"), humanSize(size))
	if !bo.interactive {
		summary += ", built in " + ui.PrettyDuration(time.Since(started))
	}
	fmt.Println(summary)
	return v, true
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fGB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fKB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%dB", n)
}

// writeSourceReceipt writes INSTALL_RECEIPT.json for a keg built from source
// (Tab.create).
func writeSourceReceipt(f *homebrew.Formula, keg, v string, bo buildOptions, res brewfile.FormulaRunResult) {
	var deps []map[string]any
	direct := map[string]bool{}
	for _, d := range directDeps(homebrew.QualifiedFormulaName(f), depFilter{}) {
		direct[d] = true
	}
	for _, d := range recursiveDeps(f, depFilter{}) {
		n := homebrew.BaseName(d)
		cur := homebrew.CurrentVersion(n)
		if cur == "" {
			continue
		}
		ver, rev, _ := strings.Cut(cur, "_")
		revision := 0
		fmt.Sscan(rev, &revision)
		deps = append(deps, map[string]any{
			"full_name": d, "version": ver, "revision": revision, "pkg_version": cur, "declared_directly": direct[d],
		})
	}
	compiler := "clang"
	if runtime.GOOS == "linux" {
		compiler = "gcc"
	}
	if cc := os.Getenv("HOMEBREW_CC"); cc != "" {
		compiler = cc
	}
	spec := "stable"
	if bo.head {
		spec = "head"
	}
	tap := f.Tap
	if tap == "" {
		tap = "homebrew/core"
	}
	r := map[string]any{
		"homebrew_version":        "5.1.15 (mise-brew)",
		"used_options":            []string{},
		"unused_options":          []string{},
		"built_as_bottle":         bo.buildBottle,
		"poured_from_bottle":      false,
		"loaded_from_api":         false,
		"installed_as_dependency": bo.asDep,
		"installed_on_request":    !bo.asDep,
		"changed_files":           []string{},
		"time":                    time.Now().Unix(),
		"source_modified_time":    res.SourceModifiedTime,
		"compiler":                compiler,
		"aliases":                 f.Aliases,
		"runtime_dependencies":    deps,
		"source": map[string]any{
			"path": nil, "tap": tap, "tap_git_head": nilIfEmpty(f.TapGitHead), "spec": spec,
			"versions": map[string]any{
				"stable": f.Versions.Stable, "head": nilIfEmpty(f.Versions.Head), "version_scheme": f.VersionScheme,
			},
		},
		"arch":     map[string]string{"arm64": "arm64", "amd64": "x86_64"}[runtime.GOARCH],
		"built_on": homebrew.BuildSystemInfo(),
		"stdlib":   nil,
	}
	if r["aliases"] == nil {
		r["aliases"] = []string{}
	}
	if deps == nil {
		r["runtime_dependencies"] = []any{}
	}
	data, _ := json.MarshalIndent(r, "", "  ")
	if err := os.WriteFile(filepath.Join(keg, "INSTALL_RECEIPT.json"), append(data, '\n'), 0o644); err != nil {
		ui.Opoo("could not write the install receipt: %v", err)
	}
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// buildPhases is FormulaInstaller#build: the downloads, the formula's
// `fetch` (online, into a staging directory) when it has one, then the
// build itself (offline after a fetch phase, else as the formula allows),
// each in its sandbox.
func buildPhases(f *homebrew.Formula, data []byte, src string, run brewfile.FormulaRun, bo buildOptions, pol brewfile.FormulaRunResult) (brewfile.FormulaRunResult, error) {
	// what the build downloads, fetched first (FormulaInstaller#fetch)
	pre := run
	pre.Phase = "fetch"
	if _, err := brewfile.RunFormula(data, formulaOptions(f, src), pre); err != nil {
		return brewfile.FormulaRunResult{}, err
	}
	os.Setenv(prefetchedEnv, "1")
	defer os.Unsetenv(prefetchedEnv)
	staging := ""
	if pol.FetchDefined && !bo.interactive {
		dir, err := os.MkdirTemp(buildTemp(), f.Name)
		if bo.debugSymbols { // Mktemp's retain_in_cache
			dir = filepath.Join(paths.MiseBrewCacheDir(), "Sources", strings.ReplaceAll(f.Name, "@", "AT"))
			_ = os.RemoveAll(dir)
			err = os.MkdirAll(dir, 0o755)
		}
		if err != nil {
			return brewfile.FormulaRunResult{}, err
		}
		staging = dir
		if !bo.keepTmp && !bo.debugSymbols {
			defer os.RemoveAll(staging)
		}
		fetch := run
		fetch.Phase, fetch.Staging = "fetch_phase", staging
		var s *sandbox.Sandbox
		if useSandbox("fetching", true) {
			s = newSandbox()
			addBuildSandboxRules(s, src, run.LogDir, "fetch")
			s.DenyReadHome(false)
			s.AllowWriteTempAndCache()
			s.AllowWritePath(staging)
			s.ProtectHomebrewState()
		}
		if _, err := runPhase(f, data, src, fetch, bo, s, true); err != nil {
			return brewfile.FormulaRunResult{}, err
		}
		run.Staging = staging
	}
	var s *sandbox.Sandbox
	if useSandbox("building", true) {
		s = newSandbox()
		addBuildSandboxRules(s, src, run.LogDir, "build")
		if bo.interactive {
			s.AllowWritePath(paths.HomeDir())
		} else {
			s.DenyReadHome(false)
		}
		s.AllowWriteXcode()
		s.AllowWriteCellar(f.Name)
		if staging != "" {
			// `fetch` has downloaded everything: the build stays offline and
			// off the download cache, apart from the package managers' caches
			s.AllowWriteSystemTemp()
			s.AllowWritePath(staging)
			for _, c := range packageManagerCaches() {
				s.AllowWritePath(c)
			}
			s.DenyAllNetwork()
		} else {
			s.AllowWriteTempAndCache()
			if !pol.Network["build"] {
				s.DenyAllNetwork()
			}
		}
		s.ProtectHomebrewState()
	}
	return runPhase(f, data, src, run, bo, s, true)
}

// runPostInstall runs a formula's post_install_steps / post_install
// against its installed keg (Formula#run_post_install), in the
// post-install sandbox.
func runPostInstall(f *homebrew.Formula, v string, data []byte, src string, bo buildOptions) bool {
	run := formulaRun(f, "post_install", bo, phaseEnv(f, v, false))
	run.Version = v
	var s *sandbox.Sandbox
	if useSandbox("running post-install", true) {
		pol := formulaPolicy(f, data, src, bo)
		s = newSandbox()
		_ = os.MkdirAll(run.LogDir, 0o755)
		s.Logfile = filepath.Join(run.LogDir, "postinstall.sandbox.log")
		s.AllowWriteLog(run.LogDir)
		s.AllowWriteXcode()
		s.AllowWriteCellar(f.Name)
		s.AddInstallHookRules(pol.Network["postinstall"])
		for _, d := range []string{"bin", "etc", "include", "lib", "sbin", "share", "var"} {
			s.AllowWritePath(filepath.Join(paths.BrewPrefix(), d))
		}
		libexec := filepath.Join(paths.BrewPrefix(), "libexec")
		_ = os.MkdirAll(libexec, 0o755)
		if paths.IsDir(libexec) {
			s.AllowWritePath(libexec)
		}
		s.ProtectHomebrewState()
		defer preserveBrewFile()()
	}
	if _, err := runPhase(f, data, src, run, bo, s, true); err != nil {
		ui.Opoo("The post-install step did not complete successfully")
		reportFormulaError(f, fmt.Sprintf("You can try again using:\n  brew postinstall %s", f.Name), err)
		return false
	}
	return true
}

// installFromSource is cmdInstall's path for -s/--HEAD: each formula is
// built, then declared in mise config without installing (mise sees the
// keg as installed).
func installFromSource(refs []pkgRef, o Opts) {
	bo := buildOptionsFrom(o)
	record := mise.RecordEnabled() && !o.Has("no-record") && !bo.asDep
	var files []string
	if record {
		files = mise.ConfigFiles()
	}
	failed := false
	for _, ref := range refs {
		if ref.kind != "formula" || ref.f == nil {
			ui.Onoe("%s: only formulae can be built from source", ref.name)
			failed = true
			continue
		}
		if o.Has("dry-run") {
			fmt.Printf("==> Would build %s from source\n", homebrew.QualifiedFormulaName(ref.f))
			continue
		}
		if _, ok := buildFormula(ref.f, bo); !ok {
			failed = true
			continue
		}
		if record && homebrew.IsLocalTap(ref.f.Tap) && !homebrew.IsLocalTapOnGitHub(ref.f.Tap) {
			ui.Odebug("%s is from the local tap %s, which mise can't install from; not recording it", ref.name, ref.f.Tap)
		} else if record && !mise.IsDeclared(ref.key(), files) {
			a := append([]string{"bootstrap", "packages", "use"}, mise.ScopeArgs()...)
			a = append(a, "-y", "--no-install", ref.key())
			if out, err := mise.MiseCombined(a...); err != nil {
				os.Stderr.Write(out)
				ui.Opoo("could not record %s in mise config: %v", ref.key(), err)
			} else if !ui.Quiet {
				fmt.Print(string(out))
			}
		}
		if txt := caveatsFor(ref); txt != "" && !ui.Quiet {
			ui.Ohai("Caveats")
			fmt.Println(txt)
		}
	}
	if failed {
		ui.Exit(1)
	}
}

// --- brew test ------------------------------------------------------------------

func cmdTest(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	if len(o.Pos) == 0 {
		ui.Odie("Invalid usage: This command requires at least 1 installed formula argument.")
	}
	bo := buildOptionsFrom(o)
	failed := false
	for _, n := range requireInstalled(o.Pos) {
		f := homebrew.LookupFormula(n)
		if f == nil {
			ui.Onoe("%s: its formula is not available", n)
			failed = true
			continue
		}
		v := homebrew.CurrentVersion(f.Name)
		if v != f.PkgVersion() && !strings.HasPrefix(v, "HEAD") {
			ui.Onoe("Testing requires the latest version of %s", homebrew.QualifiedFormulaName(f))
			failed = true
			continue
		}
		if !o.Has("force") && !f.KegOnly && !homebrew.IsKegLinked(f.Name) {
			ui.Onoe("%s is not linked", homebrew.QualifiedFormulaName(f))
			failed = true
			continue
		}
		var missing []string
		for _, d := range directDeps(homebrew.QualifiedFormulaName(f), depFilter{test: true}) {
			if !depInstalled(d) {
				missing = append(missing, d)
			}
			if g := homebrew.LookupFormula(d); g != nil {
				for _, dd := range recursiveDeps(g, depFilter{}) {
					if !depInstalled(dd) {
						missing = append(missing, dd)
					}
				}
			}
		}
		if missing = dedupe(missing); len(missing) > 0 {
			ui.Onoe("%s is missing test dependencies: %s\nInstall with `brew install %s`.",
				homebrew.QualifiedFormulaName(f), strings.Join(missing, " "), strings.Join(missing, " "))
			failed = true
			continue
		}
		src, err := formulaSource(f)
		if err != nil {
			ui.Onoe("%v", err)
			failed = true
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			ui.Onoe("%v", err)
			failed = true
			continue
		}
		ui.Oh1("Testing %s", homebrew.QualifiedFormulaName(f))
		run := formulaRun(f, "test", bo, phaseEnv(f, v, true))
		run.Version = v
		run.Head = strings.HasPrefix(v, "HEAD")
		res, err := testPhase(f, data, src, run, bo)
		switch {
		case err != nil:
			ui.Onoe("%s: failed", homebrew.QualifiedFormulaName(f))
			var fe *brewfile.FormulaError
			if errors.As(err, &fe) {
				fmt.Fprintln(os.Stderr, fe.Error())
			} else {
				fmt.Fprintln(os.Stderr, err)
			}
			failed = true
		case res.Version == "" && res.Prefix == "":
			ui.Onoe("%s defines no test", homebrew.QualifiedFormulaName(f))
			failed = true
		}
	}
	if failed {
		ui.Exit(1)
	}
}

// keysOf keeps the mise keys that belong to refs.
func keysOf(refs []pkgRef, keys []string) []string {
	want := map[string]bool{}
	for _, r := range refs {
		want[r.key()] = true
	}
	var out []string
	for _, k := range keys {
		if want[k] {
			out = append(out, k)
		}
	}
	return out
}

// reinstallFromSource is `reinstall --build-from-source`.
func reinstallFromSource(rack string, o Opts) {
	f := homebrew.LookupFormula(rack)
	if f == nil {
		ui.Odie("%s: its formula is not available, so it can't be built from source", rack)
	}
	if o.Has("dry-run") {
		fmt.Printf("==> Would build %s from source\n", homebrew.QualifiedFormulaName(f))
		return
	}
	bo := buildOptionsFrom(o)
	bo.force = true
	old := homebrew.ReadReceipt(homebrew.KegPath(rack, homebrew.CurrentVersion(rack)))
	if old != nil && old.InstalledAsDependency && !old.InstalledOnRequest {
		bo.asDep = true
	}
	if _, ok := buildFormula(f, bo); !ok {
		ui.Exit(1)
	}
	installCleanup([]string{f.Name})
}

// linuxRpathEnv is superenv's determine_rpath_paths and
// determine_dynamic_linker_path on Linux: the keg's lib, the prefix's lib
// and each runtime dependency's opt lib; a brewed glibc's ld.so.
func linuxRpathEnv(f *homebrew.Formula, head bool) [][2]string {
	keg := filepath.Join(paths.Cellar(), f.Name, f.PkgVersion(), "lib")
	// superenv's determine_rpath_paths: the keg's lib, GCC's, the runtime
	// dependencies', the prefix's (and, for --HEAD, opt/<name>/lib: that
	// keg's name is only known once it is cloned)
	rp := []string{keg}
	if head {
		rp = append(rp, filepath.Join(paths.OptDir(), f.Name, "lib"))
	}
	rp = append(rp, filepath.Join(paths.OptDir(), "gcc", "lib", "gcc", "current"))
	for _, d := range recursiveDeps(f, depFilter{}) {
		if lib := filepath.Join(paths.OptDir(), homebrew.BaseName(d), "lib"); paths.IsDir(lib) {
			rp = append(rp, lib)
		}
	}
	rp = append(rp, filepath.Join(paths.BrewPrefix(), "lib"))
	out := [][2]string{{"HOMEBREW_RPATH_PATHS", strings.Join(rp, ":")}}
	if ld := filepath.Join(paths.BrewPrefix(), "lib", "ld.so"); paths.FileExists(ld) {
		out = append(out, [2]string{"HOMEBREW_DYNAMIC_LINKER", ld})
	}
	return out
}

// phaseEnv is the environment of post_install (the user's PATH, as
// postinstall.rb has) and of tests (test.rb's Stdenv, with its Linux
// additions: CPATH, LIBRARY_PATH and LD_RUN_PATH).
func phaseEnv(f *homebrew.Formula, v string, test bool) []string {
	env := baseBuildEnv()
	p := paths.BrewPrefix()
	userPath := os.Getenv("PATH")
	prefixPath := filepath.Join(p, "bin") + ":" + filepath.Join(p, "sbin")
	pairs := [][2]string{
		{"HOMEBREW_PREFIX", p}, {"HOMEBREW_CELLAR", paths.Cellar()},
		{"PATH", strings.Trim(userPath+":"+prefixPath+":/usr/bin:/bin:/usr/sbin:/sbin", ":")},
	}
	if !test {
		return mergeEnv(env, pairs)
	}
	cc, cxx := "clang", "clang++"
	if runtime.GOOS == "linux" {
		cc, cxx = "gcc", "g++"
	}
	if v := os.Getenv("HOMEBREW_CC"); v != "" {
		cc, cxx = v, cxxFor(v)
	}
	jobs := strconv.Itoa(runtime.NumCPU())
	if v := os.Getenv("HOMEBREW_MAKE_JOBS"); v != "" {
		jobs = v
	}
	pairs = append(pairs,
		[2]string{"HOMEBREW_ENV", "std"}, [2]string{"CC", cc}, [2]string{"CXX", cxx},
		[2]string{"OBJC", cc}, [2]string{"OBJCXX", cxx}, [2]string{"MAKEFLAGS", "-j" + jobs})
	for _, k := range []string{"CFLAGS", "CXXFLAGS", "OBJCFLAGS", "OBJCXXFLAGS"} {
		pairs = append(pairs, [2]string{k, "-Os -w -pipe"})
	}
	if p != "/usr/local" {
		pairs = append(pairs, [2]string{"CPPFLAGS", "-isystem" + filepath.Join(p, "include")},
			[2]string{"LDFLAGS", "-L" + filepath.Join(p, "lib")}, [2]string{"CMAKE_PREFIX_PATH", p})
	}
	if fw := filepath.Join(p, "Frameworks"); paths.IsDir(fw) {
		pairs = append(pairs, [2]string{"CMAKE_FRAMEWORK_PATH", fw})
	}
	// Stdenv#determine_pkg_config_libdir
	var pc []string
	for _, d := range []string{filepath.Join(p, "lib", "pkgconfig"), filepath.Join(p, "share", "pkgconfig"), "/usr/lib/pkgconfig"} {
		if paths.IsDir(d) {
			pc = append(pc, d)
		}
	}
	pairs = append(pairs, [2]string{"PKG_CONFIG_LIBDIR", strings.Join(pc, ":")})
	if sdk := sdkRoot(); sdk != "" {
		pairs = append(pairs, [2]string{"SDKROOT", sdk})
	}
	if runtime.GOOS == "linux" {
		keg := filepath.Join(paths.Cellar(), f.Name, v)
		inc := filepath.Join(keg, "include") + ":" + filepath.Join(p, "include")
		lib := filepath.Join(keg, "lib") + ":" + filepath.Join(p, "lib")
		pairs = append(pairs, [2]string{"CPATH", inc}, [2]string{"LIBRARY_PATH", lib}, [2]string{"LD_RUN_PATH", lib})
	}
	return mergeEnv(env, pairs)
}

// baseBuildEnv is what Homebrew keeps of the user's environment for
// formula code.
func baseBuildEnv() []string {
	var env []string
	keep := map[string]bool{
		"HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "TERM": true, "LANG": true, "TZ": true,
		"TMPDIR": true, "DISPLAY": true, "SSH_AUTH_SOCK": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
		"GIT_SSL_CAINFO": true, "CURL_CA_BUNDLE": true, "NIX_SSL_CERT_FILE": true,
	}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		lk := strings.ToLower(k)
		if keep[k] || strings.HasPrefix(k, "LC_") || strings.HasSuffix(lk, "_proxy") ||
			(strings.HasPrefix(k, "HOMEBREW_") && k != "HOMEBREW_PATH") || strings.HasPrefix(k, "MISE_") ||
			strings.HasPrefix(k, "MISEBREW_") {
			env = append(env, kv)
		}
	}
	return env
}

// fetchSources is `brew fetch --build-from-source` / `--HEAD`: the source,
// resources and patches a build would download.
func fetchSources(f *homebrew.Formula, o Opts) bool {
	src, err := formulaSource(f)
	if err != nil {
		ui.Onoe("%v", err)
		return false
	}
	data, err := os.ReadFile(src)
	if err != nil {
		ui.Onoe("%v", err)
		return false
	}
	if o.Has("force") {
		_ = os.Setenv("MISEBREW_FETCH_FORCE", "1")
		defer os.Unsetenv("MISEBREW_FETCH_FORCE")
	}
	res, err := brewfile.RunFormula(data, formulaOptions(f, src), formulaRun(f, "fetch", buildOptionsFrom(o), nil))
	if err == nil {
		// and the formula's own `fetch`, as `brew fetch -s` runs it
		bo := buildOptionsFrom(o)
		if pol := formulaPolicy(f, data, src, bo); pol.FetchDefined {
			os.Setenv(prefetchedEnv, "1")
			defer os.Unsetenv(prefetchedEnv)
			staging, serr := os.MkdirTemp(buildTemp(), f.Name)
			if serr == nil {
				defer os.RemoveAll(staging)
				run := formulaRun(f, "fetch_phase", bo, sourceBuildEnv(f, bo, pol))
				run.Staging = staging
				var s *sandbox.Sandbox
				if useSandbox("fetching", true) {
					s = newSandbox()
					addBuildSandboxRules(s, src, run.LogDir, "fetch")
					s.DenyReadHome(false)
					s.AllowWriteTempAndCache()
					s.AllowWritePath(staging)
					s.ProtectHomebrewState()
				}
				_, err = runPhase(f, data, src, run, bo, s, true)
			}
		}
	}
	if err != nil {
		reportFormulaError(f, "", err)
		return false
	}
	for _, p := range res.Paths {
		if paths.IsDir(p) {
			fmt.Printf("Checked out to: %s\n", p)
		} else {
			fmt.Printf("Downloaded to: %s\nSHA256: %s\n", p, fileSHA(p))
		}
	}
	return true
}

// downloadCachePath is where a URL's download is cached.
func downloadCachePath(u, name string) string {
	sum := sha256.Sum256([]byte(u))
	base := urlBasename(u)
	if base == "" || base == "." || base == "/" || strings.HasPrefix(base, ".") {
		base = name
	}
	return filepath.Join(sourceCacheDir(), hex.EncodeToString(sum[:])[:16]+"--"+base)
}

// sourceCachePath is `brew --cache -s` / `--HEAD`: the main download (or
// checkout) of a source build.
func sourceCachePath(f *homebrew.Formula, head bool) string {
	u, using := f.URLs.Stable.URL, f.URLs.Stable.Using
	if head {
		u, using = f.URLs.Head.URL, "git"
		if strings.HasPrefix(u, "svn") {
			using = "svn"
		}
	}
	if using == "git" || strings.HasSuffix(u, ".git") {
		return filepath.Join(sourceCacheDir(), f.Name+"--git")
	}
	if using != "" && using != "nounzip" && using != "homebrew_curl" && using != "curl" && using != "post" {
		return filepath.Join(sourceCacheDir(), f.Name+"--"+using)
	}
	return downloadCachePath(u, f.Name)
}

func optVal(o Opts, name string) string {
	v, _ := o.Val(name)
	return v
}

// testPhase runs a formula's test in `brew test`'s sandbox.
func testPhase(f *homebrew.Formula, data []byte, src string, run brewfile.FormulaRun, bo buildOptions) (brewfile.FormulaRunResult, error) {
	var s *sandbox.Sandbox
	if useSandbox("testing "+homebrew.QualifiedFormulaName(f), false) {
		pol := formulaPolicy(f, data, src, bo)
		s = newSandbox()
		_ = os.MkdirAll(run.LogDir, 0o755)
		s.Logfile = filepath.Join(run.LogDir, "test.sandbox.log")
		s.AllowWriteTempAndCache()
		s.AllowWriteLog(run.LogDir)
		s.AllowWriteXcode()
		s.AllowWritePath(filepath.Join(paths.BrewPrefix(), "var", "homebrew", "locks"))
		s.DenyReadHome(false)
		for _, d := range []string{"var/cache", "var/log", "var/run"} {
			s.AllowWritePathIfExists(filepath.Join(paths.BrewPrefix(), d))
		}
		if !pol.Network["test"] {
			s.DenyAllNetwork()
		}
	}
	return runPhase(f, data, src, run, bo, s, true)
}

// preserveBrewFile is Sandbox.with_preserved_brew_file: where the sandbox
// can't protect HOMEBREW_PREFIX/bin/brew while allowing writes to bin, it
// is put back as it was afterwards.
func preserveBrewFile() func() {
	if sandbox.FullWriteIsolation() {
		return func() {}
	}
	brew := filepath.Join(paths.BrewPrefix(), "bin", "brew")
	fi, err := os.Lstat(brew)
	if err != nil {
		return func() {}
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		target, _ := os.Readlink(brew)
		return func() {
			if cur, err := os.Readlink(brew); err != nil || cur != target {
				_ = os.RemoveAll(brew)
				_ = os.Symlink(target, brew)
			}
		}
	}
	data, err := os.ReadFile(brew)
	if err != nil {
		return func() {}
	}
	mode := fi.Mode().Perm()
	return func() {
		cur, err := os.ReadFile(brew)
		st, serr := os.Lstat(brew)
		if err != nil || serr != nil || st.Mode()&os.ModeSymlink != 0 || string(cur) != string(data) || st.Mode().Perm() != mode {
			_ = os.RemoveAll(brew)
			_ = os.WriteFile(brew, data, mode)
			_ = os.Chmod(brew, mode)
		}
	}
}
