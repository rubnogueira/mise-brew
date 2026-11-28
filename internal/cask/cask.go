package cask

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/BurntSushi/toml"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// miseCaskRecord is what mise writes to Caskroom/<token>/<version>/.mise-cask.toml.
type miseCaskRecord struct {
	Version           string           `toml:"version"`
	AutoUpdates       bool             `toml:"auto_updates"`
	Apps              []any            `toml:"apps"`
	MetadataOnlyApps  []any            `toml:"metadata_only_apps"`
	Binaries          []any            `toml:"binaries"`
	Fonts             []any            `toml:"fonts"`
	Completions       []any            `toml:"completions"`
	FlightDirectories []any            `toml:"flight_directories"`
	Generic           []any            `toml:"generic"`
	PkgIDs            []string         `toml:"pkg_ids"`
	PruneSafe         bool             `toml:"prune_safe"`
	PruneBlocker      string           `toml:"prune_blocker"`
	Targets           []map[string]any `toml:"targets"`
}

func ReadCaskRecord(token, version string) *miseCaskRecord {
	p := filepath.Join(paths.Caskroom(), token, version, ".mise-cask.toml")
	var r miseCaskRecord
	if _, err := toml.DecodeFile(p, &r); err != nil {
		return nil
	}
	return &r
}

// PathsOf extracts paths from record entries that are strings or tables.
func PathsOf(xs []any) []string {
	var out []string
	for _, x := range xs {
		switch v := x.(type) {
		case string:
			out = append(out, v)
		case map[string]any:
			for _, k := range []string{"path", "target", "destination"} {
				if s, ok := v[k].(string); ok {
					out = append(out, s)
					break
				}
			}
		}
	}
	return out
}

// caskStanzas returns the uninstall or zap directives from the API record.
func caskStanzas(c *homebrew.Cask, kind string) []map[string]json.RawMessage {
	var out []map[string]json.RawMessage
	if c == nil {
		return nil
	}
	for _, raw := range c.Artifacts {
		var m map[string][]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		for _, entry := range m[kind] {
			var d map[string]json.RawMessage
			if json.Unmarshal(entry, &d) == nil {
				out = append(out, d)
			}
		}
	}
	return out
}

func stringsOf(raw json.RawMessage) []string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []string{s}
	}
	var arr []any
	if json.Unmarshal(raw, &arr) == nil {
		var out []string
		for _, a := range arr {
			if s, ok := a.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// CaskOps performs (or, in dry-run, describes) cask uninstall operations.
type CaskOps struct {
	seen      map[string]bool
	Dry       bool
	token     string
	stagedDir string
	failed    bool
	stash     *Stash // when set, artifacts are moved aside instead of deleted
}

// Stash keeps the artifacts a reinstall's uninstall step removed, moved to
// hidden siblings (same directory, so the same filesystem), until the
// reinstall either succeeds (Discard) or fails (Restore).
type Stash struct {
	items []stashItem
}

type stashItem struct{ orig, saved string }

func stashName(p string) string {
	return filepath.Join(filepath.Dir(p), "."+filepath.Base(p)+".mise-brew-reinstall")
}

// save moves p aside; false means p must be removed the normal way.
func (s *Stash) save(o *CaskOps, p string) bool {
	saved := stashName(p)
	if _, err := os.Lstat(saved); err == nil {
		if o.removeAll(saved) != nil {
			return false
		}
	}
	err := os.Rename(p, saved)
	if err != nil && MayEscalate(p) {
		err = o.run(true, "/bin/mv", "--", p, saved)
	}
	if err != nil {
		ui.Odebug("could not move %s aside: %v", p, err)
		return false
	}
	s.items = append(s.items, stashItem{p, saved})
	return true
}

// Restore moves the stashed artifacts back, newest first. An artifact whose
// place was taken in the meantime is left in its stash and reported.
func (s *Stash) Restore() {
	if s == nil {
		return
	}
	o := &CaskOps{}
	for i := len(s.items) - 1; i >= 0; i-- {
		it := s.items[i]
		if _, err := os.Lstat(it.orig); err == nil {
			ui.Opoo("%s was reinstalled in the meantime; the previous copy is at %s", it.orig, it.saved)
			continue
		}
		err := os.Rename(it.saved, it.orig)
		if err != nil && MayEscalate(it.orig) {
			err = o.run(true, "/bin/mv", "--", it.saved, it.orig)
		}
		if err != nil {
			ui.Onoe("could not restore %s from %s: %v", it.orig, it.saved, err)
			continue
		}
		ui.Ohai("Restored '%s'", it.orig)
	}
	s.items = nil
}

// Discard deletes the stashed artifacts.
func (s *Stash) Discard() {
	if s == nil {
		return
	}
	o := &CaskOps{}
	for _, it := range s.items {
		if err := o.removeAll(it.saved); err != nil {
			ui.Opoo("could not remove %s: %v", it.saved, err)
		}
	}
	s.items = nil
}

// Len is how many artifacts are stashed.
func (s *Stash) Len() int {
	if s == nil {
		return 0
	}
	return len(s.items)
}

// remove deletes p, or moves it into the stash when there is one.
func (o *CaskOps) remove(p string) error {
	if o.stash != nil && o.stash.save(o, p) {
		return nil
	}
	return o.removeAll(p)
}

func (o *CaskOps) say(format string, a ...any) {
	if o.Dry {
		fmt.Println("(dry run) " + fmt.Sprintf(format, a...))
		return
	}
	ui.Ohai(format, a...)
}

func (o *CaskOps) run(sudo bool, name string, args ...string) error {
	if o.Dry {
		return nil
	}
	if sudo && os.Geteuid() != 0 {
		args = append([]string{"-E", "--", name}, args...)
		name = "sudo"
	}
	ui.Odebug("%s %s", name, strings.Join(args, " "))
	cmd := exec.Command(name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// undeletable lists system directories cask stanzas may never remove (a port
// of Homebrew's MacOS::SYSTEM_DIRS). Every top-level directory is protected
// as well, see protectedPath.
var undeletable = setOf(
	"/", "/Applications", "/Applications/Utilities", "/Incompatible Software",
	"/Library", "/Library/Application Support", "/Library/Audio", "/Library/Caches",
	"/Library/ColorPickers", "/Library/ColorSync", "/Library/Components",
	"/Library/Compositions", "/Library/Contextual Menu Items", "/Library/CoreMediaIO",
	"/Library/Desktop Pictures", "/Library/Developer", "/Library/Dictionaries",
	"/Library/DirectoryServices", "/Library/Documentation", "/Library/DriverExtensions",
	"/Library/Extensions", "/Library/Filesystems", "/Library/Fonts", "/Library/Frameworks",
	"/Library/Graphics", "/Library/Image Capture", "/Library/Input Methods",
	"/Library/Internet Plug-Ins", "/Library/Java", "/Library/Java/Extensions",
	"/Library/Java/JavaVirtualMachines", "/Library/Keyboard Layouts", "/Library/Keychains",
	"/Library/LaunchAgents", "/Library/LaunchDaemons", "/Library/Logs", "/Library/Managed Preferences",
	"/Library/Messages", "/Library/Modem Scripts", "/Library/OpenDirectory",
	"/Library/PDF Services", "/Library/Perl", "/Library/PreferencePanes",
	"/Library/Preferences", "/Library/Printers", "/Library/PrivilegedHelperTools",
	"/Library/Python", "/Library/QuickLook", "/Library/QuickTime", "/Library/Receipts",
	"/Library/Ruby", "/Library/Sandbox", "/Library/Screen Savers",
	"/Library/ScriptingAdditions", "/Library/Scripts", "/Library/Security",
	"/Library/Speech", "/Library/Spelling", "/Library/Spotlight", "/Library/StartupItems",
	"/Library/SystemExtensions", "/Library/SystemProfiler", "/Library/Updates",
	"/Library/User Pictures", "/Library/Video", "/Library/WebServer", "/Library/Widgets",
	"/Library/iTunes",
	"/Network", "/System", "/System/Library", "/System/Applications", "/System/Volumes",
	"/Users", "/Users/Shared", "/Volumes", "/bin", "/cores", "/dev", "/etc", "/home",
	"/net", "/opt", "/opt/homebrew", "/private", "/private/etc", "/private/tmp",
	"/private/var", "/private/var/db", "/private/var/folders", "/private/var/log",
	"/private/var/root", "/private/var/tmp", "/private/var/vm", "/sbin", "/tmp", "/var",
	"/var/db", "/var/folders", "/var/log", "/var/root", "/var/tmp",
	"/usr", "/usr/bin", "/usr/lib", "/usr/libexec", "/usr/sbin", "/usr/share",
	"/usr/share/man", "/usr/standalone", "/usr/X11", "/usr/X11R6",
	"/usr/local", "/usr/local/Caskroom", "/usr/local/Cellar", "/usr/local/Frameworks",
	"/usr/local/Homebrew", "/usr/local/Library", "/usr/local/bin", "/usr/local/etc",
	"/usr/local/include", "/usr/local/lib", "/usr/local/libexec", "/usr/local/opt",
	"/usr/local/sbin", "/usr/local/share", "/usr/local/share/doc", "/usr/local/share/info",
	"/usr/local/share/locale", "/usr/local/share/man", "/usr/local/share/man/man1",
	"/usr/local/share/man/man2", "/usr/local/share/man/man3", "/usr/local/share/man/man4",
	"/usr/local/share/man/man5", "/usr/local/share/man/man6", "/usr/local/share/man/man7",
	"/usr/local/share/man/man8", "/usr/local/share/man/man9", "/usr/local/share/man/mann",
	"/usr/local/var", "/usr/local/var/homebrew", "/usr/local/var/lib", "/usr/local/var/log",
	"/usr/local/var/run",
)

// undeletableInHome lists directories below $HOME cask stanzas may never
// remove (a port of Homebrew's MacOS::UNDELETABLE_PATHS); $HOME itself is
// protected too.
var undeletableInHome = setOf(
	"Applications", "Desktop", "Documents", "Downloads", "Mail", "Movies", "Music",
	"Music/iTunes", "News", "Pictures", "Public", "Sites", "Utilities",
	".Trash", ".config", ".local", ".local/bin", ".local/share", ".cache", ".ssh",
	"Library", "Library/Accessibility", "Library/Accounts", "Library/Address Book Plug-Ins",
	"Library/Application Scripts", "Library/Application Support",
	"Library/Application Support/Apple", "Library/Application Support/com.apple.TCC",
	"Library/Assistants", "Library/Audio", "Library/Automator", "Library/Autosave Information",
	"Library/Caches", "Library/Calendars", "Library/ColorPickers", "Library/Colors",
	"Library/Components", "Library/Compositions", "Library/Containers", "Library/Contextual Menu Items",
	"Library/Cookies", "Library/CoreData", "Library/Developer", "Library/Dictionaries",
	"Library/Extensions", "Library/Favorites", "Library/Fonts", "Library/Frameworks",
	"Library/Group Containers", "Library/HTTPStorages", "Library/iMovie", "Library/Input Methods",
	"Library/Internet Plug-Ins", "Library/iTunes", "Library/Keyboard Layouts", "Library/Keychains",
	"Library/LaunchAgents", "Library/Logs", "Library/Mail", "Library/Messages",
	"Library/PreferencePanes", "Library/Preferences", "Library/Printers", "Library/QuickLook",
	"Library/Safari", "Library/Saved Application State", "Library/Screen Savers",
	"Library/Services", "Library/Sounds", "Library/Speech", "Library/Spelling",
	"Library/Widgets", "Library/WebKit", "Library/Workflows",
)

func setOf(xs ...string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[foldPath(x)] = true
	}
	return m
}

// foldPath normalises case on darwin, whose default filesystem ignores it
// (so /usr/LIB must count as /usr/lib).
func foldPath(p string) string {
	if runtime.GOOS == "darwin" {
		return strings.ToLower(p)
	}
	return p
}

// within reports whether p is dir or below it (case-folded on darwin).
func within(dir, p string) bool {
	d, q := foldPath(filepath.Clean(dir)), foldPath(filepath.Clean(p))
	return q == d || strings.HasPrefix(q, strings.TrimSuffix(d, "/")+"/")
}

// hasDotDot reports whether p has a ".." component.
func hasDotDot(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// ProtectedPath reports whether Homebrew would refuse to delete p: system
// directories, every top-level directory, $HOME and its standard
// subdirectories, the brew prefix and its direct children, and any ancestor
// of $HOME or the prefix.
func ProtectedPath(p string) bool {
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) || protectedLexically(p) {
		return true
	}
	// Removal acts on the last component without following it, but its
	// parent is resolved: ~/link/lib with link -> /usr is /usr/lib.
	if parent, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		if r := filepath.Join(parent, filepath.Base(p)); r != p && protectedLexically(r) {
			return true
		}
	}
	return false
}

func protectedLexically(p string) bool {
	if strings.Count(p, "/") < 2 || undeletable[foldPath(p)] {
		return true
	}
	prefix := paths.BrewPrefix()
	if within(p, prefix) || foldPath(filepath.Dir(p)) == foldPath(prefix) {
		return true
	}
	for _, h := range homeDirs() {
		if within(p, h) {
			return true // $HOME or an ancestor of it
		}
		if within(h, p) && undeletableInHome[strings.TrimPrefix(foldPath(p), foldPath(h)+"/")] {
			return true
		}
	}
	return false
}

// homeDirs returns $HOME as given and symlink-resolved (if different).
func homeDirs() []string {
	h := paths.HomeDir()
	if h == "" {
		return nil
	}
	h = filepath.Clean(h)
	if r, err := filepath.EvalSymlinks(h); err == nil && r != h {
		return []string{h, r}
	}
	return []string{h}
}

// MayEscalate reports whether a failed removal of p may be retried with sudo:
// only for paths outside $HOME (and never when $HOME is unknown).
func MayEscalate(p string) bool {
	hs := homeDirs()
	for _, h := range hs {
		if within(h, p) {
			return false
		}
	}
	return len(hs) > 0
}

// SafePaths expands globs and drops paths Homebrew refuses to delete.
func (o *CaskOps) SafePaths(patterns []string) []string {
	var out []string
	for _, raw := range patterns {
		pat, ok := homebrew.ExpandCaskPathOK(raw)
		if !ok {
			ui.Opoo("Skipping %s: the home directory is unknown", raw)
			continue
		}
		if !filepath.IsAbs(pat) {
			ui.Opoo("Skipping relative path %s", pat)
			continue
		}
		if hasDotDot(pat) {
			ui.Opoo("Skipping path with '..' %s", pat)
			continue
		}
		if ProtectedPath(pat) {
			ui.Opoo("Skipping protected path %s", pat)
			continue
		}
		matches, _ := filepath.Glob(pat)
		for _, m := range matches {
			m = filepath.Clean(m)
			if hasDotDot(m) || ProtectedPath(m) {
				ui.Opoo("Skipping protected path %s", m)
				continue
			}
			out = append(out, m)
		}
	}
	return out
}

func (o *CaskOps) removePaths(label string, ps []string) {
	for _, p := range o.SafePaths(ps) {
		o.say("Removing %s '%s'", label, p)
		if o.Dry {
			continue
		}
		if err := o.removeAll(p); err != nil {
			ui.Onoe("could not remove %s: %v", p, err)
			o.failed = true
		}
	}
}

// removeAll deletes p, retrying with sudo only for paths outside $HOME.
func (o *CaskOps) removeAll(p string) error {
	err := os.RemoveAll(p)
	if err != nil && MayEscalate(p) {
		err = o.run(true, "/bin/rm", "-rf", "--", p)
	}
	return err
}

func (o *CaskOps) trashPaths(ps []string) {
	h := paths.HomeDir()
	if h == "" {
		if len(ps) > 0 {
			ui.Opoo("Skipping trash: the home directory is unknown")
		}
		return
	}
	trash := filepath.Join(h, ".Trash")
	for _, p := range o.SafePaths(ps) {
		o.say("Trashing '%s'", p)
		if o.Dry {
			continue
		}
		dst := filepath.Join(trash, filepath.Base(p))
		if paths.FileExists(dst) {
			dst += " " + time.Now().Format("15.04.05")
		}
		if err := os.Rename(p, dst); err != nil {
			if !MayEscalate(p) {
				ui.Opoo("could not trash %s: %v", p, err)
			} else if err := o.run(true, "/bin/mv", "--", p, dst); err != nil {
				ui.Opoo("could not trash %s: %v", p, err)
			}
		}
	}
}

func (o *CaskOps) rmdirPaths(ps []string) {
	for _, p := range o.SafePaths(ps) {
		if !paths.IsDir(p) {
			continue
		}
		_ = os.Remove(filepath.Join(p, ".DS_Store"))
		entries, _ := os.ReadDir(p)
		if len(entries) > 0 {
			continue
		}
		o.say("Removing directory '%s'", p)
		if !o.Dry {
			if os.Remove(p) != nil && MayEscalate(p) {
				_ = o.run(true, "/bin/rmdir", "--", p)
			}
		}
	}
}

func (o *CaskOps) launchctl(labels []string) {
	uid := strconv.Itoa(os.Getuid())
	for _, l := range labels {
		user := exec.Command("launchctl", "print", "gui/"+uid+"/"+l).Run() == nil
		system := exec.Command("launchctl", "print", "system/"+l).Run() == nil
		if user {
			o.say("Removing launchctl service %s", l)
			_ = o.run(false, "launchctl", "bootout", "gui/"+uid+"/"+l)
		}
		if system {
			o.say("Removing launchctl service %s", l)
			_ = o.run(true, "launchctl", "bootout", "system/"+l)
		}
		if !homebrew.ValidVersion(l) {
			continue // a label is a single file name, never a path
		}
		dirs := []string{"/Library/LaunchAgents", "/Library/LaunchDaemons"}
		if h := paths.HomeDir(); h != "" {
			dirs = append([]string{filepath.Join(h, "Library", "LaunchAgents")}, dirs...)
		}
		for _, dir := range dirs {
			p := filepath.Join(dir, l+".plist")
			if paths.FileExists(p) {
				o.removePaths("launchctl plist", []string{p})
			}
		}
	}
}

func osascript(script string) (string, error) {
	out, err := exec.Command("osascript", "-e", script).Output()
	return strings.TrimSpace(string(out)), err
}

func (o *CaskOps) quit(bundleIDs []string) {
	for _, id := range bundleIDs {
		running, _ := osascript(fmt.Sprintf(`application id %q is running`, id))
		if running != "true" {
			continue
		}
		o.say("Quitting application '%s'...", id)
		if o.Dry {
			continue
		}
		_, _ = osascript(fmt.Sprintf(`tell application id %q to quit`, id))
		for i := 0; i < 10; i++ {
			if r, _ := osascript(fmt.Sprintf(`application id %q is running`, id)); r != "true" {
				break
			}
			time.Sleep(time.Second)
		}
	}
}

func (o *CaskOps) signal(raw json.RawMessage) {
	var pairs [][]string
	if json.Unmarshal(raw, &pairs) != nil {
		var one []string
		if json.Unmarshal(raw, &one) == nil && len(one) == 2 {
			pairs = [][]string{one}
		}
	}
	for _, p := range pairs {
		if len(p) != 2 {
			continue
		}
		sig, id := p[0], p[1]
		pids, _ := osascript(fmt.Sprintf(`tell application "System Events" to get the unix id of every process whose bundle identifier is %q`, id))
		for _, pid := range strings.Split(pids, ",") {
			pid = strings.TrimSpace(pid)
			if pid == "" {
				continue
			}
			o.say("Signalling '%s' to application ID '%s' (pid %s)", sig, id, pid)
			_ = o.run(false, "kill", "-"+sig, pid)
		}
	}
}

func (o *CaskOps) loginItems(names []string) {
	for _, n := range names {
		o.say("Removing login item %s", n)
		if !o.Dry {
			_, _ = osascript(fmt.Sprintf(`tell application "System Events" to delete every login item whose name is %q`, n))
		}
	}
}

func (o *CaskOps) kext(ids []string) {
	for _, id := range ids {
		o.say("Unloading kernel extension %s", id)
		_ = o.run(true, "kextunload", "-b", id)
		out, _ := exec.Command("kextfind", "-b", id).Output()
		var ps []string
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if l != "" {
				ps = append(ps, l)
			}
		}
		o.removePaths("kernel extension", ps)
	}
}

func (o *CaskOps) script(raw json.RawMessage) {
	var s struct {
		Executable  string   `json:"executable"`
		Args        []string `json:"args"`
		Sudo        bool     `json:"sudo"`
		MustSucceed *bool    `json:"must_succeed"`
	}
	if json.Unmarshal(raw, &s) != nil {
		var exe string
		if json.Unmarshal(raw, &exe) != nil {
			return
		}
		s.Executable = exe
	}
	exe := homebrew.ExpandUserPath(s.Executable)
	if !filepath.IsAbs(exe) {
		exe = filepath.Join(o.stagedDir, exe)
	}
	o.say("Running uninstall script %s", s.Executable)
	if err := o.run(s.Sudo, exe, s.Args...); err != nil && (s.MustSucceed == nil || *s.MustSucceed) {
		ui.Opoo("uninstall script %s failed: %v", s.Executable, err)
	}
}

func (o *CaskOps) pkgutil(patterns []string) {
	for _, pat := range patterns {
		out, _ := exec.Command("pkgutil", "--pkgs="+pat).Output()
		for _, id := range strings.Fields(string(out)) {
			o.forgetPkg(id)
		}
	}
}

func (o *CaskOps) forgetPkg(id string) {
	info, err := exec.Command("pkgutil", "--pkg-info-plist", id).Output()
	if err != nil {
		return
	}
	volume, location := "/", ""
	if v := plistString(info, "volume"); v != "" {
		volume = v
	}
	location = plistString(info, "install-location")
	root := filepath.Join(volume, location)
	files, _ := exec.Command("pkgutil", "--only-files", "--files", id).Output()
	dirs, _ := exec.Command("pkgutil", "--only-dirs", "--files", id).Output()
	var fl []string
	for _, f := range strings.Split(strings.TrimSpace(string(files)), "\n") {
		if f != "" {
			fl = append(fl, filepath.Join(root, f))
		}
	}
	o.say("Uninstalling packages with sudo; the password may be necessary: %s (%d files)", id, len(fl))
	if !o.Dry && len(fl) > 0 {
		cmd := exec.Command("sudo", "/usr/bin/xargs", "-0", "/bin/rm", "-f", "--")
		cmd.Stdin = bytes.NewBufferString(strings.Join(fl, "\x00"))
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			ui.Opoo("removing files of %s: %v", id, err)
		}
	}
	var dl []string
	for _, d := range strings.Split(strings.TrimSpace(string(dirs)), "\n") {
		if d != "" && d != "." {
			dl = append(dl, filepath.Join(root, d))
		}
	}
	sort.Slice(dl, func(i, j int) bool { return len(dl[i]) > len(dl[j]) })
	for _, d := range dl {
		if ProtectedPath(d) {
			continue
		}
		if entries, err := os.ReadDir(d); err == nil && len(entries) == 0 && !o.Dry {
			_ = o.run(true, "/bin/rmdir", "--", d)
		}
	}
	_ = o.run(true, "pkgutil", "--forget", id)
}

// plistString pulls a <key>k</key><string>v</string> value out of XML plist output.
func plistString(plist []byte, key string) string {
	s := string(plist)
	i := strings.Index(s, "<key>"+key+"</key>")
	if i < 0 {
		return ""
	}
	rest := s[i:]
	a := strings.Index(rest, "<string>")
	b := strings.Index(rest, "</string>")
	if a < 0 || b < a {
		return ""
	}
	return rest[a+8 : b]
}

// runStanzas executes uninstall/zap directives in Homebrew's order.
func (o *CaskOps) runStanzas(stanzas []map[string]json.RawMessage) {
	order := []string{"early_script", "launchctl", "quit", "signal", "login_item", "kext", "script", "pkgutil", "delete", "trash", "rmdir"}
	for _, key := range order {
		for _, st := range stanzas {
			raw, ok := st[key]
			if !ok {
				continue
			}
			switch key {
			case "early_script", "script":
				o.script(raw)
			case "launchctl":
				o.launchctl(stringsOf(raw))
			case "quit":
				o.quit(stringsOf(raw))
			case "signal":
				o.signal(raw)
			case "login_item":
				o.loginItems(stringsOf(raw))
			case "kext":
				o.kext(stringsOf(raw))
			case "pkgutil":
				o.pkgutil(stringsOf(raw))
			case "delete":
				o.removePaths("file", stringsOf(raw))
			case "trash":
				o.trashPaths(stringsOf(raw))
			case "rmdir":
				o.rmdirPaths(stringsOf(raw))
			}
		}
	}
}

// NativeUninstallCask removes a cask the way `brew uninstall --cask` does:
// uninstall stanza, the artifacts mise recorded, then the Caskroom entry.
func NativeUninstallCask(token string, zap, dry bool) error {
	return nativeUninstallCask(token, zap, dry, nil)
}

// UninstallCaskForReinstall is NativeUninstallCask, but the artifacts it
// removes (apps, fonts, binaries, `delete` paths, ...) are moved aside so the
// caller can put them back with Stash.Restore if the reinstall fails, or
// drop them with Stash.Discard once it succeeded. Script, launchctl, pkgutil
// and trash steps cannot be undone this way.
func UninstallCaskForReinstall(token string, zap bool) (*Stash, error) {
	st := &Stash{}
	err := nativeUninstallCask(token, zap, false, st)
	return st, err
}

func nativeUninstallCask(token string, zap, dry bool, stash *Stash) error {
	room := filepath.Join(paths.Caskroom(), token)
	if !homebrew.ValidName(token) || filepath.Dir(filepath.Clean(room)) != paths.Caskroom() {
		return fmt.Errorf("refusing to uninstall %q: not a Caskroom entry", token)
	}
	c := homebrew.LookupCask(token)
	version := homebrew.CurrentCaskVersion(token)
	staged := filepath.Join(room, version)
	o := &CaskOps{Dry: dry, token: token, stagedDir: staged, stash: stash}
	if !dry {
		ui.Ohai("Uninstalling Cask %s", token)
	}
	o.runStanzas(caskStanzas(c, "uninstall"))

	if rec := ReadCaskRecord(token, version); rec != nil {
		for _, id := range rec.PkgIDs {
			if out, err := exec.Command("pkgutil", "--pkg-info", id).Output(); err == nil && len(out) > 0 {
				o.forgetPkg(id)
			}
		}
		o.RemoveArtifacts("App", PathsOf(rec.Apps))
		o.RemoveArtifacts("Binary", PathsOf(rec.Binaries))
		o.RemoveArtifacts("Font", PathsOf(rec.Fonts))
		o.RemoveArtifacts("Completion", PathsOf(rec.Completions))
		o.RemoveArtifacts("Artifact", PathsOf(rec.Generic))
		for _, t := range rec.Targets {
			if u, ok := t["uninstall"].(bool); ok && !u {
				continue
			}
			if p, ok := t["path"].(string); ok {
				o.RemoveArtifacts("Target", []string{p})
			}
		}
	} else if c != nil {
		for _, a := range CaskFallbackTargets(c) {
			o.RemoveArtifacts(a.Kind, []string{a.Target})
		}
	}
	if zap {
		if !dry {
			ui.Ohai("Implied `brew uninstall --cask %s`", token)
		}
		o.runStanzas(caskStanzas(c, "zap"))
	}
	o.say("Purging files for version %s of Cask %s", version, token)
	if !dry {
		if err := o.removeAll(room); err != nil {
			return err
		}
		fmt.Printf("%s%s was successfully uninstalled!\n", ui.Badge(), token)
	}
	if o.failed {
		return fmt.Errorf("some files of %s could not be removed", token)
	}
	return nil
}

// symlinkedArtifacts are linked (not moved) into place; like Homebrew's
// Symlinked#unlink they are removed only while they are still symlinks.
var symlinkedArtifacts = map[string]bool{"Binary": true, "Completion": true, "Manpage": true}

// RemoveArtifacts removes symlinks and recorded artifacts (apps, fonts, ...).
func (o *CaskOps) RemoveArtifacts(kind string, ps []string) {
	if o.seen == nil {
		o.seen = map[string]bool{}
	}
	for _, raw := range ps {
		p, ok := homebrew.ExpandCaskPathOK(raw)
		if !ok {
			ui.Opoo("Skipping %s '%s': the home directory is unknown", kind, raw)
			continue
		}
		if !filepath.IsAbs(p) || hasDotDot(p) {
			ui.Opoo("Skipping %s with unsafe path '%s'", kind, p)
			continue
		}
		p = filepath.Clean(p)
		if o.seen[p] {
			continue
		}
		o.seen[p] = true
		fi, err := os.Lstat(p)
		if err != nil {
			continue
		}
		isLink := fi.Mode()&os.ModeSymlink != 0
		if symlinkedArtifacts[kind] && !isLink {
			continue
		}
		verb := "Removing"
		if isLink {
			verb = "Unlinking"
		}
		if ProtectedPath(p) {
			ui.Opoo("Skipping protected path %s", p)
			continue
		}
		o.say("%s %s '%s'", verb, kind, p)
		if o.Dry {
			continue
		}
		if err := o.remove(p); err != nil {
			ui.Onoe("could not remove %s: %v", p, err)
			o.failed = true
		}
	}
}

// CaskFallbackTargets lists where Homebrew put a cask's artifacts, for casks
// installed without a mise record (.mise-cask.toml), e.g. by Homebrew itself.
func CaskFallbackTargets(c *homebrew.Cask) []homebrew.CaskArtifact {
	var out []homebrew.CaskArtifact
	for _, raw := range c.Artifacts {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		for k, v := range m {
			var list []any
			if json.Unmarshal(v, &list) != nil || len(list) == 0 {
				continue
			}
			source, _ := list[0].(string)
			if source == "" {
				continue
			}
			target := filepath.Base(source)
			if len(list) > 1 {
				if opts, ok := list[1].(map[string]any); ok {
					if t, ok := opts["target"].(string); ok && t != "" {
						target = t
					}
				}
			}
			var kind, dir string
			switch k {
			case "app":
				kind, dir = "App", homebrew.CaskAppdir()
			case "suite":
				kind, dir = "Suite", homebrew.CaskAppdir()
			case "binary":
				kind, dir = "Binary", filepath.Join(paths.BrewPrefix(), "bin")
			case "font":
				kind, dir = "Font", "~/Library/Fonts"
			case "manpage":
				section := strings.TrimPrefix(filepath.Ext(strings.TrimSuffix(target, ".gz")), ".")
				if section == "" {
					continue
				}
				kind, dir = "Manpage", filepath.Join(paths.BrewPrefix(), "share", "man", "man"+section)
			case "bash_completion":
				kind, dir = "Completion", filepath.Join(paths.BrewPrefix(), "etc", "bash_completion.d")
				target = strings.TrimSuffix(target, ".bash")
			case "zsh_completion":
				kind, dir = "Completion", filepath.Join(paths.BrewPrefix(), "share", "zsh", "site-functions")
				if target = strings.TrimSuffix(target, ".zsh"); !strings.HasPrefix(filepath.Base(target), "_") {
					target = filepath.Join(filepath.Dir(target), "_"+filepath.Base(target))
				}
			case "fish_completion":
				kind, dir = "Completion", filepath.Join(paths.BrewPrefix(), "share", "fish", "vendor_completions.d")
				target = strings.TrimSuffix(target, ".fish") + ".fish"
			default:
				continue
			}
			if hasDotDot(target) {
				ui.Opoo("Skipping %s with unsafe target '%s'", kind, target)
				continue
			}
			p, ok := homebrew.ExpandCaskPathOK(target)
			if ok && !filepath.IsAbs(p) {
				p, ok = homebrew.ExpandCaskPathOK(filepath.Join(dir, p))
			}
			if !ok {
				ui.Opoo("Skipping %s '%s': the home directory is unknown", kind, target)
				continue
			}
			out = append(out, homebrew.CaskArtifact{Kind: kind, Name: source, Target: p})
		}
	}
	return out
}
