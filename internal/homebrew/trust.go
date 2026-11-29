package homebrew

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/rubnogueira/mise-brew/internal/paths"
)

// Homebrew's tap trust (trust.rb, trust/store.rb): formulae, casks and
// commands from non-official taps load only once trusted, the decisions
// kept in ${XDG_CONFIG_HOME}/homebrew/trust.json (or ~/.homebrew/trust.json).

var trustKeys = map[string]string{"tap": "trustedtaps", "formula": "trustedformulae", "cask": "trustedcasks", "command": "trustedcommands"}

// TrustTypes in the order Homebrew lists them.
var TrustTypes = []string{"tap", "formula", "cask", "command"}

// UserConfigHome is HOMEBREW_USER_CONFIG_HOME.
func UserConfigHome() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "homebrew")
	}
	return filepath.Join(paths.HomeDir(), ".homebrew")
}

// TrustFile is where trust decisions are kept.
func TrustFile() string { return filepath.Join(UserConfigHome(), "trust.json") }

// TrustNotRequired is HOMEBREW_NO_REQUIRE_TAP_TRUST.
func TrustNotRequired() bool { return os.Getenv("HOMEBREW_NO_REQUIRE_TAP_TRUST") != "" }

func loadTrust() map[string][]string {
	out := map[string][]string{}
	b, err := os.ReadFile(TrustFile())
	if err != nil {
		return out
	}
	var raw map[string]any
	if json.Unmarshal(b, &raw) != nil {
		return out
	}
	for k, v := range raw {
		var list []string
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				list = append(list, strings.ToLower(fmt.Sprint(e)))
			}
		default:
			list = append(list, strings.ToLower(fmt.Sprint(x)))
		}
		out[k] = list
	}
	return out
}

// ErrInsecureTrustStore is Homebrew's InsecureTrustStoreError.
var ErrInsecureTrustStore = errors.New("insecure trust store")

func secureTrustPath(p, what string) error {
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%w: Refusing to write insecure trust store: %s %s is not owned by the current user", ErrInsecureTrustStore, what, p)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%w: Refusing to write insecure trust store: %s %s is group or world writable", ErrInsecureTrustStore, what, p)
	}
	return nil
}

func writeTrust(store map[string][]string) error {
	file := TrustFile()
	dir := filepath.Dir(file)
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		_ = os.Chmod(dir, 0o700)
	}
	if err := secureTrustPath(dir, "trust store directory"); err != nil {
		return err
	}
	if fi, err := os.Lstat(file); err == nil {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%w: Refusing to write insecure trust store: trust store is not a regular file", ErrInsecureTrustStore)
		}
		if err := secureTrustPath(file, "trust store"); err != nil {
			return err
		}
	}
	empty := true
	for _, v := range store {
		if len(v) > 0 {
			empty = false
		}
	}
	if empty {
		err := os.Remove(file)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	keys := make([]string, 0, len(store))
	for k := range store {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("{\n")
	for i, k := range keys {
		vals, _ := json.Marshal(store[k])
		ind, _ := json.MarshalIndent(json.RawMessage(vals), "  ", "  ")
		fmt.Fprintf(&b, "  %q: %s", k, ind)
		if i < len(keys)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("}\n")
	tmp, err := os.CreateTemp(dir, ".trust.json.")
	if err != nil {
		return err
	}
	if _, err := tmp.WriteString(b.String()); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	tmp.Close()
	_ = os.Chmod(tmp.Name(), 0o600)
	return os.Rename(tmp.Name(), file)
}

// withTrustLock serialises read-modify-write cycles of the store.
func withTrustLock(f func(map[string][]string) (bool, error)) (bool, error) {
	_ = os.MkdirAll(UserConfigHome(), 0o700)
	lock, err := os.OpenFile(filepath.Join(UserConfigHome(), ".trust.json.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err == nil {
		defer lock.Close()
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	}
	store := loadTrust()
	changed, err := f(store)
	if err != nil || !changed {
		return changed, err
	}
	return true, writeTrust(store)
}

// TrustedEntries lists the trusted names of one type.
func TrustedEntries(typ string) []string { return loadTrust()[trustKeys[typ]] }

// Trust records name (lowercased) as trusted; false if it already was.
func Trust(typ, name string) (bool, error) {
	name = strings.ToLower(name)
	key := trustKeys[typ]
	return withTrustLock(func(s map[string][]string) (bool, error) {
		for _, e := range s[key] {
			if e == name {
				return false, nil
			}
		}
		s[key] = append(s[key], name)
		sort.Strings(s[key])
		return true, nil
	})
}

// Untrust removes name; false if it wasn't trusted.
func Untrust(typ, name string) (bool, error) {
	name = strings.ToLower(name)
	key := trustKeys[typ]
	return withTrustLock(func(s map[string][]string) (bool, error) {
		var keep []string
		removed := false
		for _, e := range s[key] {
			if e == name {
				removed = true
				continue
			}
			keep = append(keep, e)
		}
		if !removed {
			return false, nil
		}
		if len(keep) == 0 {
			delete(s, key)
		} else {
			s[key] = keep
		}
		return true, nil
	})
}

// ReplaceTrust is Trust.replace!: the store becomes exactly entries.
func ReplaceTrust(entries [][2]string) error {
	_, err := withTrustLock(func(s map[string][]string) (bool, error) {
		for k := range s {
			delete(s, k)
		}
		for _, e := range entries {
			key := trustKeys[e[0]]
			n := strings.ToLower(e[1])
			if !containsString(s[key], n) {
				s[key] = append(s[key], n)
			}
		}
		for k := range s {
			sort.Strings(s[k])
		}
		return true, nil
	})
	return err
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func normaliseRemote(r string) string {
	r = strings.ToLower(strings.TrimSpace(r))
	r = strings.TrimSuffix(strings.TrimSuffix(r, "/"), ".git")
	r = strings.TrimPrefix(r, "git@github.com:")
	for _, p := range []string{"https://", "http://", "ssh://git@", "git://"} {
		r = strings.TrimPrefix(r, p)
	}
	return strings.TrimPrefix(r, "github.com/")
}

// SameRemote is Tap.same_remote?.
func SameRemote(a, b string) bool {
	return a != "" && b != "" && normaliseRemote(a) == normaliseRemote(b)
}

// TapRemote is the tap's remote ("" when it is the default GitHub one).
func TapRemote(tap string) string {
	tap = strings.ToLower(tap)
	if u := ConfiguredTapURLs()[tap]; u != "" && !SameRemote(u, DefaultTapRemote(tap)) {
		return u
	}
	if IsLocalTap(tap) {
		if out, err := gitOrigin(LocalTapPath(tap)); err == nil && out != "" && !SameRemote(out, DefaultTapRemote(tap)) {
			return out
		}
	}
	return ""
}

// DefaultTapRemote is https://github.com/user/homebrew-repo.
func DefaultTapRemote(tap string) string {
	parts := strings.SplitN(strings.ToLower(tap), "/", 2)
	if len(parts) != 2 {
		return ""
	}
	return "https://github.com/" + parts[0] + "/homebrew-" + strings.TrimPrefix(parts[1], "homebrew-")
}

// TapReference is Tap#reference: the name, or the remote URL for a tap
// with a custom remote.
func TapReference(tap string) string {
	if r := TapRemote(tap); r != "" {
		return strings.ToLower(r)
	}
	return strings.ToLower(tap)
}

// OfficialTap is Tap#official? (and on its canonical remote).
func OfficialTap(tap string) bool {
	return strings.HasPrefix(strings.ToLower(tap), "homebrew/") && TapRemote(tap) == ""
}

// TrustedTap is Trust.trusted_tap?.
func TrustedTap(tap string) bool {
	if OfficialTap(tap) {
		return true
	}
	ref, remote := TapReference(tap), TapRemote(tap)
	for _, e := range TrustedEntries("tap") {
		if e == ref || (remote != "" && SameRemote(e, remote)) {
			return true
		}
	}
	return false
}

// Trusted is Trust.trusted?(type, full_name).
func Trusted(typ, full string) bool {
	full = strings.ToLower(full)
	entries := TrustedEntries(typ)
	if containsString(entries, full) {
		return true
	}
	if typ == "tap" {
		return TrustedTap(full)
	}
	i := strings.LastIndex(full, "/")
	if strings.Count(full, "/") != 2 {
		return false
	}
	tap, item := full[:i], full[i+1:]
	if TrustedTap(tap) {
		return true
	}
	if ref := TapReference(tap); ref != tap && containsString(entries, ref+"/"+item) {
		return true
	}
	return false
}

// ItemTrustName is how a tap's item is recorded: tap/name, or
// remote/name for a tap with a custom remote.
func ItemTrustName(tap, item string) string {
	return TapReference(tap) + "/" + strings.ToLower(item)
}

// UntrustedTapError is Homebrew's refusal to load an untrusted item.
type UntrustedTapError struct{ Type, Name, Tap string }

func (e *UntrustedTapError) Error() string {
	return fmt.Sprintf("Refusing to load %s %s from untrusted tap %s.\nRun `brew trust --%s %s` or `brew trust %s` to trust it.",
		e.Type, e.Name, e.Tap, e.Type, e.Name, e.Tap)
}

// RequireTrusted is Trust.require_trusted_formula!/require_trusted_cask!:
// nil when tap is trusted, the item is, or (for install, reinstall and
// upgrade) the user named it fully qualified or passed --tap=tap.
func RequireTrusted(typ, tap, item, command string, argv []string) error {
	tap = strings.ToLower(tap)
	if TrustNotRequired() || tap == "" || TrustedTap(tap) {
		return nil
	}
	full := tap + "/" + strings.ToLower(item)
	if Trusted(typ, full) {
		return nil
	}
	if typ != "command" && (command == "install" || command == "reinstall" || command == "upgrade") {
		for i, a := range argv {
			a = strings.ToLower(a)
			if a == full || a == "--tap="+tap || (a == "--tap" && i+1 < len(argv) && strings.ToLower(argv[i+1]) == tap) {
				return nil
			}
		}
	}
	return &UntrustedTapError{Type: typ, Name: full, Tap: tap}
}

// UntrustedTaps lists the installed non-official taps that aren't trusted.
func UntrustedTaps() []string {
	var out []string
	for t := range ConfiguredTaps() {
		if !OfficialTap(t) && !TrustedTap(t) {
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}
