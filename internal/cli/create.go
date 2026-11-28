package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// `brew create` (dev-cmd/create.rb, formula_creator.rb).

var createModes = []string{"autotools", "cabal", "cmake", "crystal", "go", "meson", "node", "perl", "python", "ruby", "rust", "zig"}

// disallowedFormulaReason is MissingFormula.disallowed_reason.
func disallowedFormulaReason(name string) string {
	n := strings.ToLower(name)
	switch {
	case n == "gem" || regexp.MustCompile(`^rubygems?$`).MatchString(n):
		return "macOS provides gem as part of Ruby. To install a newer version:\n  brew install ruby\n"
	case n == "pip":
		return "pip is part of the python formula:\n  brew install python\n"
	case n == "pil":
		return "Instead of PIL, consider pillow:\n  brew install pillow\n"
	case n == "macruby":
		return "MacRuby has been discontinued. Consider RubyMotion:\n  brew install --cask rubymotion\n"
	case regexp.MustCompile(`(?:lib)?lzma`).MatchString(n):
		return "lzma is now part of the xz formula:\n  brew install xz\n"
	case n == "gsutil":
		return "gsutil is available through pip:\n  pip3 install gsutil\n"
	case n == "gfortran":
		return "GNU Fortran is part of the GCC formula:\n  brew install gcc\n"
	case n == "play", n == "haskell-platform", n == "mysqldump-secure", n == "ngrok", n == "cargo",
		n == "cargo-completion", n == "uconv", n == "postgresql", n == "postgres":
		return "disallowed"
	}
	return ""
}

func rubyInspect(s string) string {
	b, _ := json.Marshal(s)
	q := string(b)
	q = strings.ReplaceAll(q, `<`, "<")
	q = strings.ReplaceAll(q, `>`, ">")
	q = strings.ReplaceAll(q, `&`, "&")
	return strings.ReplaceAll(q, "#{", `\#{`)
}

func readLine(prompt string) string {
	fmt.Print(prompt)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(line)
}

func newFormulaPath(tap, name string) string {
	dir := filepath.Join(homebrew.LocalTapPath(tap), "Formula")
	if tap == "homebrew/core" {
		sub := string(name[0])
		if strings.HasPrefix(name, "lib") {
			sub = "lib"
		}
		if paths.IsDir(filepath.Join(dir, sub)) {
			return filepath.Join(dir, sub, strings.ToLower(name)+".rb")
		}
	}
	return filepath.Join(dir, strings.ToLower(name)+".rb")
}

func newCaskPath(tap, token string) string {
	dir := filepath.Join(homebrew.LocalTapPath(tap), "Casks")
	if tap == "homebrew/cask" {
		sub := string(token[0])
		if strings.HasPrefix(token, "font-") {
			sub = "font/font-" + string(strings.TrimPrefix(token, "font-")[0])
		}
		return filepath.Join(dir, sub, strings.ToLower(token)+".rb")
	}
	return filepath.Join(dir, strings.ToLower(token)+".rb")
}

// caskTokenFrom is Cask::Utils.token_from.
func caskTokenFrom(name string) string {
	t := strings.ToLower(name)
	t = strings.ReplaceAll(t, "+", "-plus-")
	t = regexp.MustCompile(`[ _·•]`).ReplaceAllString(t, "-")
	t = regexp.MustCompile(`[^\w@-]`).ReplaceAllString(t, "")
	t = regexp.MustCompile(`--+`).ReplaceAllString(t, "-")
	return strings.TrimSuffix(strings.TrimPrefix(t, "-"), "-")
}

func downloadForCreate(url, name string) (string, string, error) {
	dst := filepath.Join(paths.MiseBrewCacheDir(), "downloads", "create", name+"--"+filepath.Base(strings.SplitN(url, "?", 2)[0]))
	if err := download(url, dst, "", false); err != nil {
		return "", "", err
	}
	return dst, fileSHA(dst), nil
}

func cmdCreate(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	var mode string
	n := 0
	for _, m := range append(append([]string{}, createModes...), "cask") {
		if o.Has(m) {
			n++
			if m != "cask" {
				mode = m
			}
		}
	}
	if n > 1 {
		ui.Odie("Options --%s are mutually exclusive.", strings.Join(append(createModes, "cask"), ", --"))
	}
	if o.Has("cask") && o.Has("HEAD") {
		ui.Odie("Options --cask and --HEAD are mutually exclusive.")
	}
	if _, ok := o.Val("set-license"); ok && o.Has("cask") {
		ui.Odie("Options --cask and --set-license are mutually exclusive.")
	}
	if len(o.Pos) != 1 {
		ui.Odie("Invalid usage: This command requires exactly 1 URL argument.")
	}
	url := o.Pos[0]
	setName, _ := o.Val("set-name")
	setVersion, _ := o.Val("set-version")
	setLicense, _ := o.Val("set-license")
	tapFlag, _ := o.Val("tap")
	fetch := !o.Has("no-fetch")
	if o.Has("cask") {
		createCask(url, strings.TrimSpace(setName), setVersion, tapFlag, fetch)
		return
	}
	tap := "homebrew/core"
	if tapFlag != "" {
		tap = tapArg(tapFlag)
	}
	head := o.Has("HEAD")
	name := setName
	var ghUser, ghRepo string
	if m := regexp.MustCompile(`github\.com/(?P<user>[^/]+)/(?P<repo>[^/]+).*`).FindStringSubmatch(url); m != nil {
		ghUser, ghRepo = m[1], m[2]
		if strings.HasSuffix(ghRepo, ".git") {
			ghRepo = strings.TrimSuffix(ghRepo, ".git")
			head = true
		}
		if name == "" {
			name = ghRepo
		}
	} else if name == "" {
		stem := version.Stem(url)
		if strings.HasPrefix(stem, "index.cgi") && strings.Contains(stem, "=") {
			name = stem[strings.LastIndex(stem, "=")+1:]
		} else {
			pv := version.Parse(stem)
			name = regexp.MustCompile(`[-_.]?`+regexp.QuoteMeta(pv)+`$`).ReplaceAllString(stem, "")
		}
	}
	ver := setVersion
	versionInURL := false
	if ver == "" {
		versionInURL = version.Detect(url, "") != ""
	}
	var gh map[string]any
	if fetch && ghUser != "" {
		if b, err := homebrew.HttpGet(fmt.Sprintf("https://api.github.com/repos/%s/%s", ghUser, ghRepo), "application/vnd.github+json"); err == nil {
			_ = json.Unmarshal(b, &gh)
		}
		if ver == "" && !versionInURL && !head {
			if b, err := homebrew.HttpGet(fmt.Sprintf("https://api.github.com/repos/%s/%s/releases/latest", ghUser, ghRepo), "application/vnd.github+json"); err == nil {
				var rel struct {
					TagName string `json:"tag_name"`
				}
				if json.Unmarshal(b, &rel) == nil && rel.TagName != "" {
					url = fmt.Sprintf("https://github.com/%s/%s/archive/refs/tags/%s.tar.gz", ghUser, ghRepo, rel.TagName)
					tv := strings.TrimPrefix(rel.TagName, "v")
					if version.Detect(url, "") == tv {
						versionInURL = true
					} else {
						ver = tv
					}
				}
			}
		}
	}
	if setName == "" {
		if c := readLine(fmt.Sprintf("Formula name [%s]: ", name)); c != "" {
			name = c
		}
	}
	if !homebrew.IsLocalTap(tap) {
		ui.Odie("No available tap %s.", tap)
	}
	if !o.Has("force") {
		if disallowedFormulaReason(name) != "" {
			ui.Odie("The formula '%s' is not allowed to be created.\nIf you really want to create this formula use `--force`.", name)
		}
		if real, ok := homebrew.AliasIndex[name]; ok {
			ui.Odie("The formula '%s' is already aliased to '%s'.\nPlease check that you are not creating a duplicate.\nTo force creation use `--force`.", real, name)
		}
	}
	if name == "" {
		ui.Odie("name is blank!")
	}
	path := newFormulaPath(tap, name)
	if paths.FileExists(path) {
		ui.Odie("%s already exists", path)
	}
	if ver == "" && !versionInURL {
		ui.Odie("Version cannot be determined from URL. Explicitly set the version with `--set-version` instead.")
	}
	sha, desc, homepage, license := "", "", "", setLicense
	if fetch {
		if !head {
			file, sum, err := downloadForCreate(url, name)
			if err != nil {
				ui.Odie("%v", err)
			}
			b := make([]byte, 100)
			if f, err := os.Open(file); err == nil {
				k, _ := f.Read(b)
				f.Close()
				if strings.HasPrefix(strings.ToLower(strings.TrimSpace(string(b[:k]))), "<!doctype html") {
					ui.Odie("Downloaded URL is not archive")
				}
			}
			sha = sum
		}
		if gh != nil {
			if d, ok := gh["description"].(string); ok {
				desc = strings.TrimSuffix(d, ".")
			}
			if h, ok := gh["homepage"].(string); ok && h != "" {
				homepage = h
			} else {
				homepage = "https://github.com/" + fmt.Sprint(gh["full_name"])
			}
			if l, ok := gh["license"].(map[string]any); ok && l["spdx_id"] != nil {
				license = fmt.Sprint(l["spdx_id"])
			}
		}
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(renderFormulaTemplate(name, mode, desc, homepage, url, ver, versionInURL, sha, license, head)), 0o644); err != nil {
		ui.Odie("%v", err)
	}
	delete(homebrew.TapIndexCache, tap)
	if mode == "python" {
		ui.Opoo("Add the formula's Python resources with `brew update-python-resources %s`.", name)
	}
	fmt.Printf("Please audit and test formula before submitting:\n  HOMEBREW_NO_INSTALL_FROM_API=1 brew audit --new %s\n  HOMEBREW_NO_INSTALL_FROM_API=1 brew install --build-from-source --verbose --debug %s\n  HOMEBREW_NO_INSTALL_FROM_API=1 brew test %s\n", name, name, name)
	openInEditor(path)
}

func latestVersionedPython() string {
	best := ""
	for _, n := range homebrew.FormulaAPI.Names() {
		if strings.HasPrefix(n, "python@") && (best == "" || version.Compare(strings.TrimPrefix(n, "python@"), strings.TrimPrefix(best, "python@")) > 0) {
			best = n
		}
	}
	if best == "" {
		return "python"
	}
	return best
}

// renderFormulaTemplate is FormulaCreator#write_formula!'s ERB template.
func renderFormulaTemplate(name, mode, desc, homepage, url, ver string, versionInURL bool, sha, license string, head bool) string {
	var b strings.Builder
	w := func(s string) { b.WriteString(s + "\n") }
	w("# Documentation: https://docs.brew.sh/Formula-Cookbook")
	w("#                https://docs.brew.sh/rubydoc/Formula")
	w("# PLEASE REMOVE ALL GENERATED COMMENTS BEFORE SUBMITTING YOUR PULL REQUEST!")
	w("class " + brewfile.FormulaClassName(name) + " < Formula")
	if mode == "python" {
		w("  include Language::Python::Virtualenv")
		w("")
	}
	w("  desc " + rubyInspect(desc))
	w("  homepage " + rubyInspect(homepage))
	if !head {
		w("  url " + rubyInspect(url))
		if !versionInURL {
			w("  version " + rubyInspect(strings.TrimPrefix(ver, "v")))
		}
		w("  sha256 " + rubyInspect(sha))
	}
	w("  license " + rubyInspect(license))
	if head {
		w("  head " + rubyInspect(url))
	}
	w("")
	switch mode {
	case "cabal":
		w(`  depends_on "cabal-install" => :build`)
		w(`  depends_on "ghc" => :build`)
		w(`  depends_on "gmp"`)
		w("")
		w(`  uses_from_macos "libffi"`)
	case "cmake":
		w(`  depends_on "cmake" => :build`)
	case "crystal":
		w(`  depends_on "crystal" => :build`)
	case "go":
		w(`  depends_on "go" => :build`)
	case "meson":
		w(`  depends_on "meson" => :build`)
		w(`  depends_on "ninja" => :build`)
	case "node":
		w(`  depends_on "node"`)
	case "perl":
		w(`  uses_from_macos "perl"`)
		w("")
		w(`  # Add CPAN dependencies as resources`)
		w(`  # resource "" do`)
		w(`  #   url ""`)
		w(`  #   sha256 ""`)
		w(`  # end`)
	case "python":
		w(`  depends_on ` + rubyInspect(latestVersionedPython()))
	case "ruby":
		w(`  depends_on "ruby"`)
	case "rust":
		w(`  depends_on "rust" => :build`)
	case "zig":
		w(`  depends_on "zig" => :build`)
	case "":
		w(`  # depends_on "cmake" => :build`)
	}
	w("")
	if mode != "node" && mode != "python" {
		w("  deny_network_access!")
		w("")
	}
	fetches := map[string][]string{
		"cabal":   {`    system "cabal", "v2-update"`, `    system "cabal", "v2-install", "--only-download", *std_cabal_v2_args`},
		"crystal": {`    system "shards", "install", "--production", "--skip-postinstall"`},
		"go":      {`    system "go", "mod", "download"`},
		"ruby":    {`    ENV["BUNDLE_PATH"] = ".bundle"`, "", `    system "bundle", "cache", "--no-install"`},
		"rust":    {`    system "cargo", "fetch", *std_cargo_fetch_args`},
		"zig":     {`    system "zig", "build", "--fetch"`},
	}
	if lines, ok := fetches[mode]; ok {
		w("  def fetch")
		for _, l := range lines {
			w(l)
		}
		w("  end")
		w("")
	}
	w("  def install")
	switch mode {
	case "cabal":
		w(`    system "cabal", "v2-install", *std_cabal_v2_args`)
	case "cmake":
		w(`    system "cmake", "-S", ".", "-B", "build", *std_cmake_args`)
		w(`    system "cmake", "--build", "build"`)
		w(`    system "cmake", "--install", "build"`)
	case "autotools":
		w(`    # Remove unrecognized options if they cause configure to fail`)
		w(`    # https://docs.brew.sh/rubydoc/Formula.html#std_configure_args-instance_method`)
		w(`    system "./configure", "--disable-silent-rules", *std_configure_args`)
		w(`    system "make", "install" # if this fails, try separate make/make install steps`)
	case "crystal":
		w(`    system "shards", "build", *std_shards_args`)
		w(`    bin.install ` + rubyInspect("bin/"+name))
	case "go":
		w(`    system "go", "build", *std_go_args`)
	case "meson":
		w(`    system "meson", "setup", "build", *std_meson_args`)
		w(`    system "meson", "compile", "-C", "build", "--verbose"`)
		w(`    system "meson", "install", "-C", "build"`)
	case "node":
		w(`    system "npm", "install", *std_npm_args`)
		w(`    bin.install_symlink libexec.glob("bin/*")`)
	case "perl":
		w(`    ENV.prepend_create_path "PERL5LIB", libexec/"lib/perl5"`)
		w(`    ENV.prepend_path "PERL5LIB", libexec/"lib"`)
		w("")
		w(`    # Stage additional dependency (` + "`Makefile.PL`" + ` style).`)
		w(`    # resource("").stage do`)
		w(`    #   system "perl", "Makefile.PL", "INSTALL_BASE=#{libexec}"`)
		w(`    #   system "make"`)
		w(`    #   system "make", "install"`)
		w(`    # end`)
		w("")
		w(`    # Stage additional dependency (` + "`Build.PL`" + ` style).`)
		w(`    # resource("").stage do`)
		w(`    #   system "perl", "Build.PL", "--install_base", libexec`)
		w(`    #   system "./Build"`)
		w(`    #   system "./Build", "install"`)
		w(`    # end`)
		w("")
		w(`    bin.install name`)
		w(`    bin.env_script_all_files(libexec/"bin", PERL5LIB: ENV["PERL5LIB"])`)
	case "python":
		w(`    virtualenv_install_with_resources`)
	case "ruby":
		w(`    ENV["GEM_HOME"] = libexec`)
		w("")
		w(`    system "bundle", "install", "--local"`)
		w(`    system "gem", "build", "#{name}.gemspec"`)
		w(`    system "gem", "install", "--ignore-dependencies", "#{name}-#{version}.gem"`)
		w("")
		w(`    bin.install libexec/"bin/#{name}"`)
		w(`    bin.env_script_all_files(libexec/"bin", GEM_HOME: ENV["GEM_HOME"])`)
	case "rust":
		w(`    system "cargo", "install", *std_cargo_args`)
	case "zig":
		w(`    system "zig", "build", *std_zig_args`)
	default:
		w(`    # Remove unrecognized options if they cause configure to fail`)
		w(`    # https://docs.brew.sh/rubydoc/Formula.html#std_configure_args-instance_method`)
		w(`    system "./configure", "--disable-silent-rules", *std_configure_args`)
		w(`    # system "cmake", "-S", ".", "-B", "build", *std_cmake_args`)
	}
	w("  end")
	w("")
	w("  test do")
	w("    # `test do` will create, run in and delete a temporary directory.")
	w("    #")
	w("    # This test will fail and we won't accept that! For Homebrew/homebrew-core")
	w("    # this will need to be a test that verifies the functionality of the")
	w("    # software. Run the test with `brew test " + name + "`.")
	w("    #")
	w("    # The installed folder is not in the path, so use the entire path to any")
	w("    # executables being tested: `system bin/\"program\", \"do\", \"something\"`.")
	w(`    system "false"`)
	w("  end")
	w("end")
	return b.String()
}

func createCask(url, setName, setVersion, tapFlag string, fetch bool) {
	name := setName
	if name == "" {
		stem := version.Stem(url)
		stem = stem[strings.LastIndex(stem, "=")+1:]
		if c := readLine(fmt.Sprintf("Cask name [%s]: ", stem)); c != "" {
			name = c
		} else {
			name = stem
		}
	}
	token := caskTokenFrom(name)
	if regexp.MustCompile(`\d`).MatchString(regexp.MustCompile(`@.*\z`).ReplaceAllString(token, "")) {
		ui.Opoo("'%s' contains digits. If they are a version number, remove them from the token and file name.", token)
	}
	tap := "homebrew/cask"
	if tapFlag != "" {
		tap = tapArg(tapFlag)
	}
	if !homebrew.IsLocalTap(tap) {
		ui.Odie("No available tap %s.", tap)
	}
	path := newCaskPath(tap, token)
	if paths.FileExists(path) {
		ui.Odie("Cask '%s' already exists. Run `brew edit --cask %s` to edit it.", token, token)
	}
	ver := setVersion
	if ver == "" {
		ver = version.Detect(regexp.MustCompile(`x86(?:_64)?`).ReplaceAllString(strings.ReplaceAll(url, token, ""), ""), "")
	}
	interpolated, sha, app := url, "", ""
	if ver != "" {
		if fetch {
			file, sum, err := downloadForCreate(url, token)
			if err != nil {
				ui.Odie("%v", err)
			}
			sha = sum
			app = findAppIn(file)
		}
		interpolated = strings.ReplaceAll(url, ver, "#{version}")
	}
	if app == "" {
		app = name + ".app"
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	src := fmt.Sprintf(`cask %q do
  version %q
  sha256 %q

  url %q
  name %q
  desc ""
  homepage ""

  livecheck do
    url ""
    strategy ""
  end

  depends_on macos: ""

  app %q

  # Install and launch the app, then run `+"`brew generate-zap %s`"+`.
  zap trash: ""
end
`, token, ver, sha, interpolated, name, app, token)
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		ui.Odie("%v", err)
	}
	fmt.Printf("Please run `brew audit --cask --new %s` before submitting, thanks.\n", token)
	openInEditor(path)
}

// findAppIn is create.rb's find_app_in: the one shallowest .app in the
// unpacked download.
func findAppIn(file string) string {
	dir, err := os.MkdirTemp(buildTemp(), "brew-create")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(dir)
	if err := extractDownload(file, dir, filepath.Base(file)); err != nil {
		ui.Opoo("Unable to unpack the download to find its app.")
		return ""
	}
	byDepth := map[int][]string{}
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.IsDir() && strings.HasSuffix(p, ".app") {
			rel, _ := filepath.Rel(dir, p)
			d := strings.Count(rel, "/")
			byDepth[d] = append(byDepth[d], rel)
			return filepath.SkipDir
		}
		return nil
	})
	var depths []int
	for d := range byDepth {
		depths = append(depths, d)
	}
	sort.Ints(depths)
	if len(depths) == 0 || len(byDepth[depths[0]]) != 1 {
		return ""
	}
	return byDepth[depths[0]][0]
}
