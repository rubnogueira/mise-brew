package cli

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// `brew bump-cask-pr` (dev-cmd/bump-cask-pr.rb with BumpVersionParser).

// HOMEBREW_MACOS_NEWEST_SUPPORTED
const macOSNewestSupported = "26"

type caskBumpVersions struct {
	general, arm, intel, linuxArm, linuxIntel string
}

func (v caskBumpVersions) of(t string) string {
	return map[string]string{"general": v.general, "arm": v.arm, "intel": v.intel, "linux_arm": v.linuxArm, "linux_intel": v.linuxIntel}[t]
}

func (v caskBumpVersions) archSpecific() bool { return v.arm != "" || v.intel != "" }

// caskVersionCompare is Livecheck::LivecheckVersion for casks: the
// comma-separated parts compared in turn.
func caskVersionCompare(a, b string) int {
	pa, pb := strings.Split(a, ","), strings.Split(b, ",")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		if c := version.Compare(pa[i], pb[i]); c != 0 {
			return c
		}
	}
	return cmpInt(len(pa), len(pb))
}

func beforeComma(v string) string { return strings.SplitN(v, ",", 2)[0] }

type caskBump struct {
	o                          Opts
	token, full, tap, path     string
	dryRun, writeOnly, commit  bool
	defaultOS                  string // the macOS version used for :macos values
	orig                       string
	languages                  []string
	onSystem, onOS             bool
	supportsMacOS, supportsLin bool
}

func caskTagSym(os, arch string) string {
	if os == "linux" {
		return map[string]string{"arm": "arm64", "intel": "x86_64"}[arch] + "_linux"
	}
	sym := macOSSymbols[os]
	if arch == "arm" {
		return "arm64_" + sym
	}
	return sym
}

// describeContent evaluates cask contents on (os, arch).
func (c *caskBump) describeContent(content, osName, arch, lang string) (*caskDescription, error) {
	plat := &brewfile.FormulaPlatform{OS: "linux", Arch: map[string]string{"arm": "arm64", "intel": "x86_64"}[arch]}
	if osName != "linux" {
		plat.OS, plat.MacOSVersion = "macos", osName
	}
	o := brewfile.FormulaOptions{Name: c.token, FullName: c.full, Tap: c.tap, Path: c.path, Prefix: paths.BrewPrefix(),
		Cellar: paths.Cellar(), Repository: paths.BrewRepository(), Cache: paths.MiseBrewCacheDir(), Platform: plat, Language: lang}
	out, err := brewfile.DescribeCask([]byte(content), o)
	if err != nil {
		return nil, err
	}
	d := &caskDescription{}
	if err := json.Unmarshal([]byte(out), d); err != nil {
		return nil, err
	}
	api, _, err := brewfile.EvalCask([]byte(content), o)
	if err == nil {
		_ = json.Unmarshal([]byte(api), &d.api)
	}
	return d, nil
}

func (d *caskDescription) archTypes() []string {
	do, _ := d.api["depends_on"].(map[string]any)
	var out []string
	for _, a := range anyList(do["arch"]) {
		if m, _ := a.(map[string]any); m != nil {
			t := fmt.Sprint(m["type"])
			if !contains(out, t) {
				out = append(out, t)
			}
		}
	}
	return out
}

func (c *caskBump) replaceStanzaValue(contents, name, old, nw, within string) string {
	if old == nw {
		return contents
	}
	e := newRbEditor(contents)
	if e.caskReplaceStanzaValue(name, old, nw, within) == 0 {
		if newRbEditor(contents).caskReplaceStanzaValue(name, nw, nw, within) > 0 {
			return contents
		}
		ui.Odie("Could not find '%s' stanza with value %s!", name, caskLiteral(old))
	}
	return e.process()
}

func (c *caskBump) scope(contents, name string, systems []string) string {
	e := newRbEditor(contents)
	for _, s := range systems {
		if e.caskStanzaExists(name, "on_"+s) {
			return "on_" + s
		}
	}
	return ""
}

func (c *caskBump) unsupportedNested(contents, name, system string) bool {
	e := newRbEditor(contents)
	return e.caskStanzaAnywhere(name, "on_"+system) && !e.caskStanzaExists(name, "on_"+system)
}

type caskSysOption struct{ os, arch, system, versionType string }

// systemOptions is generate_system_options.
func (c *caskBump) systemOptions(v caskBumpVersions, first *caskDescription) []caskSysOption {
	systems := map[string]string{"macos": c.defaultOS, "linux": "linux"}
	type sv struct {
		caskSysOption
		version string
	}
	var list []sv
	for _, p := range []struct{ t, system, arch string }{{"arm", "macos", "arm"}, {"intel", "macos", "intel"},
		{"linux_arm", "linux", "arm"}, {"linux_intel", "linux", "intel"}} {
		if x := v.of(p.t); x != "" {
			list = append(list, sv{caskSysOption{systems[p.system], p.arch, p.system, p.t}, x})
		}
	}
	if len(list) > 0 {
		sort.SliceStable(list, func(i, j int) bool { return caskVersionCompare(list[i].version, list[j].version) < 0 })
		var out []caskSysOption
		for i := len(list) - 1; i >= 0; i-- {
			out = append(out, list[i].caskSysOption)
		}
		return out
	}
	var oses [][2]string
	var arches []string
	if c.onSystem {
		oses = [][2]string{{systems["macos"], "macos"}, {"linux", "linux"}}
		arches = []string{"intel", "arm"}
	} else {
		oses = [][2]string{{systems["macos"], "macos"}}
		arches = first.archTypes()
		if len(arches) == 0 {
			arches = []string{"arm"}
		}
	}
	var out []caskSysOption
	for _, o := range oses {
		for _, a := range arches {
			out = append(out, caskSysOption{o[0], a, o[1], "general"})
		}
	}
	return out
}

func latestOr(v string) string {
	if v == "latest" {
		return ":latest"
	}
	return v
}

// replaceVersionAndChecksum is replace_version_and_checksum.
func (c *caskBump) replaceVersionAndChecksum(newHash string, v caskBumpVersions, contents string) string {
	contents = c.splitRoot(v, contents)
	first, err := c.describeContent(c.orig, c.defaultOS, "arm", "")
	if err != nil {
		ui.Odie("%v", err)
	}
	for _, so := range c.systemOptions(v, first) {
		old, err := c.describeContent(c.orig, so.os, so.arch, "")
		if err != nil {
			ui.Odie("%v", err)
		}
		if so.os != "linux" && old.DependsOnLinux {
			continue
		}
		if so.os == "linux" && old.DependsOnMacOS {
			continue
		}
		if archs := old.archTypes(); len(archs) > 0 && !contains(archs, so.arch) {
			continue
		}
		oldV := old.Version
		if oldV == "" {
			continue
		}
		skip := false
		for _, scope := range []string{so.system, so.arch} {
			if c.unsupportedNested(contents, "version", scope) || c.unsupportedNested(contents, "sha256", scope) {
				skip = true
			}
		}
		if skip {
			continue
		}
		bump := v.of(so.versionType)
		if bump == "" {
			continue
		}
		vscope := c.scope(contents, "version", []string{so.system, so.arch})
		if vscope == "on_"+so.arch && v.general == "" && c.onOS && c.supportsMacOS && c.supportsLin {
			ui.Odie("Cannot update one platform because its `version` stanza is shared across operating systems.")
		}
		if vscope == "" && v.general == "" {
			ui.Odie("Platform-specific bumps require existing platform-scoped `version` stanzas.")
		}
		contents = c.replaceStanzaValue(contents, "version", latestOr(oldV), latestOr(bump), vscope)
		tmp, err := c.describeContent(contents, so.os, so.arch, "")
		if err != nil {
			ui.Odie("%v", err)
		}
		oldHash := tmp.SHA256
		if oldHash == "" {
			ui.Odie("%s: No checksum is defined for :%s. Add `depends_on arch:` or an operating system `depends_on` to declare unsupported platforms.", c.token, caskTagSym(so.os, so.arch))
		}
		if oldHash == "no_check" {
			oldHash = ":no_check"
		}
		if newHash != "" && newHash != ":no_check" && oldHash == newHash {
			continue
		}
		cscope := c.scope(contents, "sha256", []string{so.system, so.arch})
		switch {
		case tmp.Version == "latest" || newHash == ":no_check":
			if newHash != "" && newHash != ":no_check" {
				ui.Opoo("Ignoring specified `--sha256=` argument.")
			}
			if oldHash != ":no_check" {
				contents = c.replaceStanzaValue(contents, "sha256", oldHash, ":no_check", cscope)
			}
		case oldHash == ":no_check" && newHash != ":no_check":
			if newHash != "" && (!v.archSpecific() || cscope != "") {
				contents = c.replaceStanzaValue(contents, "sha256", ":no_check", newHash, cscope)
			}
		case newHash != "" && len(c.languages) == 0 && (!c.onSystem || cscope != "" || v.archSpecific()):
			contents = c.replaceStanzaValue(contents, "sha256", oldHash, newHash, cscope)
		case oldHash != ":no_check":
			if newHash != "" {
				ui.Opoo("Multiple checksum replacements required; ignoring specified `--sha256` argument.")
			}
			langs := c.languages
			if len(langs) == 0 {
				langs = []string{""}
			}
			for _, lang := range langs {
				nc, err := c.describeContent(contents, so.os, so.arch, lang)
				if err != nil || nc.URL == "" {
					continue
				}
				dst := caskCachePath(&homebrew.Cask{Token: c.token, Version: nc.Version, URL: nc.URL})
				ui.Ohai("Downloading %s", nc.URL)
				_ = os.Remove(dst)
				if err := download(nc.URL, dst, "", false); err != nil {
					ui.Odie("%v", err)
				}
				validateTar(dst)
				if sum := fileSHA(dst); nc.SHA256 != sum {
					contents = c.replaceStanzaValue(contents, "sha256", nc.SHA256, sum, cscope)
				}
			}
		}
	}
	return contents
}

// splitRoot is split_root_version_and_checksum.
func (c *caskBump) splitRoot(v caskBumpVersions, contents string) string {
	if !v.archSpecific() {
		return contents
	}
	e := newRbEditor(contents)
	rv, ok := e.caskFirstStanzaValue("version", "root")
	if ok && c.onOS && c.supportsLin {
		ui.Odie("Platform-specific bumps require existing platform-scoped `version` stanzas.")
	}
	if ok && !e.caskStanzaAnywhere("version", "on_arm") && !e.caskStanzaAnywhere("version", "on_intel") {
		e.caskReplaceRootStanzaWithArchBlocks("version", rv)
		contents = e.process()
	}
	e = newRbEditor(contents)
	rs, ok := e.caskFirstStanzaValue("sha256", "root")
	if ok && !strings.HasPrefix(rs, ":") && !e.caskStanzaAnywhere("sha256", "on_arm") && !e.caskStanzaAnywhere("sha256", "on_intel") {
		e.caskReplaceRootStanzaWithArchBlocks("sha256", rs)
		contents = e.process()
	}
	return contents
}

func (e *rbEditor) onOSBlocksExist() bool {
	names := []string{"on_macos", "on_linux", "on_system"}
	for _, s := range macOSSymbols {
		names = append(names, "on_"+s)
	}
	var walk func([]*rbStanza) bool
	walk = func(l []*rbStanza) bool {
		for _, s := range l {
			if (s.block && contains(names, s.name)) || walk(s.body) {
				return true
			}
		}
		return false
	}
	return walk(e.children)
}

func cmdBumpCaskPR(args []string) {
	o := parseArgs(args, nil, nil)
	o.applyGlobal()
	for _, p := range [][2]string{{"dry-run", "write-pr-to"}, {"write-only", "write-pr-to"}, {"version", "version-arm"},
		{"version", "version-intel"}, {"version", "version-linux-arm"}, {"version", "version-linux-intel"}} {
		if o.Has(p[0]) && o.Has(p[1]) {
			ui.Odie("Options --%s and --%s are mutually exclusive.", p[0], p[1])
		}
	}
	if o.Has("commit") && !o.Has("write-only") {
		ui.Odie("Option --commit requires --write-only.")
	}
	if len(o.Pos) != 1 {
		ui.Odie("Invalid usage: This command requires exactly 1 cask argument.")
	}
	homebrew.EnsureAPI()
	var c *homebrew.Cask
	for retried := false; ; retried = true {
		name := strings.ToLower(homebrew.StripCoreTap(o.Pos[0]))
		if strings.Count(name, "/") == 2 {
			c = homebrew.LookupTapCask(name)
		} else {
			c = homebrew.LookupCask(name)
		}
		if c != nil || retried {
			break
		}
		// CoreCaskTap.instance.install(force: true)
		runSelf("tap", "--force", "homebrew/cask")
		homebrew.CaskCache = map[string]*homebrew.Cask{}
	}
	if c == nil {
		ui.Odie("Cask '%s' is unavailable: No Cask with this name exists.", o.Pos[0])
	}
	tap := c.Tap
	if tap == "" {
		tap = "homebrew/cask"
	}
	if !homebrew.IsLocalTap(tap) {
		ui.Odie("This cask is not in a tap!")
	}
	dir := homebrew.LocalTapPath(tap)
	if !paths.IsDir(filepath.Join(dir, ".git")) {
		ui.Odie("This cask's tap is not a Git repository!")
	}
	if !tapAllowBump(tap, c.Token) {
		ui.Odie("Whoops, the %s cask has its version update\npull requests automatically opened by BrewTestBot every ~3 hours!\nWe'd still love your contributions, though, so try another one\nthat is excluded from autobump list (i.e. it has 'no_autobump!'\nmethod or 'livecheck' block with 'skip'.)\n", c.Token)
	}
	writeOnly := o.Has("write-only")
	if !writeOnly && ghTooManyOpenPRs(tap) {
		ui.Odie("You have too many PRs open: close or merge some first!")
	}
	get := func(k string) string { v, _ := o.Val(k); return strings.TrimSpace(v) }
	v := caskBumpVersions{get("version"), get("version-arm"), get("version-intel"), get("version-linux-arm"), get("version-linux-intel")}
	if v.general == "" && v.arm == "" && v.intel == "" && v.linuxArm == "" && v.linuxIntel == "" {
		ui.Odie("Invalid usage: `--version` must not be empty.")
	}
	newHash := ""
	if h, ok := o.Val("sha256"); ok {
		if strings.TrimSpace(h) == "" {
			ui.Odie("Invalid usage: `--sha256` must not be empty.")
		}
		newHash = h
		if h == "no_check" || h == ":no_check" {
			newHash = ":no_check"
		}
	}
	newURL, hasURL := o.Val("url")
	if hasURL {
		if strings.TrimSpace(newURL) == "" {
			ui.Odie("Invalid usage: `--url` must not be empty.")
		}
		if _, err := url.Parse(newURL); err != nil {
			ui.Odie("Invalid usage: `--url` is not valid.")
		}
	}
	writePRTo, _ := o.Val("write-pr-to")
	if writePRTo != "" && v.general == "" && v.arm == "" && v.intel == "" && v.linuxArm == "" && v.linuxIntel == "" {
		ui.Odie("Invalid usage: `--write-pr-to` requires a new version.")
	}
	full := c.Token
	if tap != "homebrew/cask" {
		full = tap + "/" + c.Token
	}
	path := filepath.Join(dir, filepath.FromSlash(c.RubySourcePath))
	if c.RubySourcePath == "" || !fileExists(path) {
		if p, err := fetchSourceFile(sourceFor(full, Opts{flags: map[string]string{"cask": ""}})); err == nil {
			path = p
		}
	}
	origBytes, err := os.ReadFile(path)
	if err != nil {
		ui.Odie("%v", err)
	}
	b := &caskBump{o: o, token: c.Token, full: full, tap: tap, path: path, dryRun: o.Has("dry-run"), writeOnly: writeOnly,
		commit: o.Has("commit"), defaultOS: macOSNewestSupported, orig: string(origBytes)}
	if hostOS, _, mv := homebrew.TargetPlatform(); hostOS == "macos" && mv > 0 {
		b.defaultOS = fmt.Sprint(mv)
	}
	cur, err := b.describeContent(b.orig, b.defaultOS, "arm", "")
	if err != nil {
		ui.Odie("%v", err)
	}
	b.languages = cur.Languages
	b.onSystem = cur.onSystem()
	b.onOS = newRbEditor(b.orig).onOSBlocksExist()
	b.supportsMacOS, b.supportsLin = !cur.DependsOnLinux, !cur.DependsOnMacOS

	// check_throttle
	bv := v.arm
	for _, x := range []string{v.intel, v.linuxArm, v.linuxIntel, v.general} {
		if bv == "" {
			bv = x
		}
	}
	if cur.LivecheckThrottle != nil && bv != "latest" {
		t := version.Tokens(bv)
		patch := 0
		if len(t) > 2 {
			fmt.Sscan(t[2], &patch)
		}
		if patch%*cur.LivecheckThrottle != 0 {
			ui.Odie("%s should only be updated every %d releases on multiples of %d", c.Token, *cur.LivecheckThrottle, *cur.LivecheckThrottle)
		}
	}
	shortened := func(x string) string {
		if beforeComma(x) == beforeComma(cur.Version) {
			return x
		}
		return beforeComma(x)
	}
	if !writeOnly {
		repo := tapRemoteRepository(dir)
		if repo == "" {
			ui.Odie("%s tap does not have a remote repository!", tap)
		}
		rel, _ := filepath.Rel(dir, path)
		official := homebrew.OfficialTap(tap)
		ghCheckDuplicatePullRequests(c.Token, repo, rel, "open", "", ui.Quiet, official, false)
		for _, x := range []string{v.general, v.arm, v.intel, v.linuxArm, v.linuxIntel} {
			if x != "" {
				ghCheckDuplicatePullRequests(c.Token, repo, rel, "", shortened(x), ui.Quiet, official, false)
			}
		}
	}

	branch := "bump-" + c.Token
	message := ""
	contents := b.orig
	if hasURL {
		message = c.Token + ": update URL"
		e := newRbEditor(contents)
		if err := e.caskReplaceFirstStanzaValue("url", newURL); err != nil {
			ui.Odie("%v", err)
		}
		contents = e.process()
	}
	branchVersion := bv
	if branchVersion != "" {
		commitVersion := shortened(branchVersion)
		branch = "bump-" + c.Token + "-" + strings.NewReplacer(",", "-", ":", "-").Replace(branchVersion)
		if message == "" {
			message = c.Token + " " + commitVersion
		}
		if v.arm != "" && v.intel == "" {
			branch += "-arm-only"
			message += " (arm only)"
		} else if v.intel != "" && v.arm == "" {
			branch += "-intel-only"
			message += " (intel only)"
		}
		before := contents
		contents = b.replaceVersionAndChecksum(newHash, v, contents)
		if contents == before {
			ui.Odie("Unable to update cask")
		}
	}
	if message == "" && newHash != "" {
		message = c.Token + ": update checksum"
	}
	if !b.dryRun {
		if err := writeKeepingMode(path, []byte(contents)); err != nil {
			ui.Odie("%v", err)
		}
	}
	var except []string
	if os.Getenv("HOMEBREW_TEST_BOT_AUTOBUMP") != "" {
		except = []string{"min_os", "rosetta", "signing"}
		if !o.Has("no-audit") {
			a := []string{"audit", "--cask", "--online", "--fix", "--skip-style", "--only=min_os", full}
			if b.dryRun {
				ui.Ohai("brew %s", strings.Join(a, " "))
			} else {
				runSelf(a...)
			}
		}
	}
	auditArgs := []string{"audit", "--cask", "--online", "--fix", full, "--except=" + strings.Join(except, ",")}
	switch {
	case b.dryRun && o.Has("no-audit"):
		ui.Ohai("Skipping `brew audit`")
	case b.dryRun:
		ui.Ohai("brew %s", strings.Join(auditArgs, " "))
	case o.Has("no-audit"):
		ui.Ohai("Skipping `brew audit`")
	default:
		if runSelf(auditArgs...) != 0 {
			_ = writeKeepingMode(path, origBytes)
			ui.Odie("`brew audit` failed!")
		}
	}
	switch {
	case o.Has("no-style"):
		ui.Ohai("Skipping `brew style --fix`")
	case b.dryRun:
		ui.Ohai("brew style --fix %s", filepath.Base(path))
	default:
		ui.Ohai("brew style --fix %s", filepath.Base(path))
		ui.Opoo("Skipping `brew style --fix`: RuboCop needs Homebrew's Ruby, which mise-brew replaces with mise.")
	}
	userMsg, _ := o.Val("message")
	prMessage := bumpPRMessage("bump-cask-pr", userMsg)
	if writePRTo != "" {
		now, _ := os.ReadFile(path)
		data, _ := json.Marshal(om{{"base", strings.TrimSpace(gitOut(dir, "rev-parse", "HEAD"))}, {"version", branchVersion},
			{"title", message}, {"body", prMessage}, {"casks", map[string]string{c.Token: string(now)}}})
		_ = writeKeepingMode(path, origBytes)
		_ = os.MkdirAll(writePRTo, 0o755)
		if err := os.WriteFile(filepath.Join(writePRTo, c.Token+".json"), data, 0o644); err != nil {
			ui.Odie("%v", err)
		}
		return
	}
	if writeOnly && !b.commit {
		return
	}
	forkOrg, _ := o.Val("fork-org")
	u := bumpCreatePR(bumpInfo{tap, branch, message, prMessage, []bumpCommit{{path, b.orig, message, nil}}},
		b.dryRun, o.Has("no-fork") || writeOnly, forkOrg, b.commit)
	if u == "" {
		return
	}
	if o.Has("no-browse") {
		fmt.Println(u)
	} else {
		browserOpen(u)
	}
}
