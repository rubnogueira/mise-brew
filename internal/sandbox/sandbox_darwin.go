package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// macOS: the command runs under sandbox-exec with Homebrew's Seatbelt
// profile (extend/os/mac/sandbox.rb), as `mise exec --deny-*` does.

const sandboxExec = "/usr/bin/sandbox-exec"

// HelperArg is unused on macOS (sandbox-exec applies the profile).
const HelperArg = "__misebrew-sandbox"

// RunHelper is Linux's launcher; macOS never starts it.
func RunHelper() {
	fmt.Fprintln(os.Stderr, "Error: the sandbox launcher is only used on Linux")
	os.Exit(1)
}

// Available reports whether sandbox-exec is there.
func Available() (bool, string) {
	if fi, err := os.Stat(sandboxExec); err == nil && fi.Mode()&0o111 != 0 {
		return true, ""
	}
	return false, "The sandbox is not available."
}

// FullWriteIsolation: Seatbelt covers every kind of write.
func FullWriteIsolation() bool { return true }

func homeWritePaths(home string) []string {
	return []string{filepath.Join(home, "Library/Developer"), filepath.Join(home, "Library/Caches/org.swift.swiftpm")}
}

// AllowWriteSystemTemp lets the command write /private/tmp, /private/var/tmp,
// the per-user temporary and cache folders and HOMEBREW_TEMP.
func (s *Sandbox) AllowWriteSystemTemp() {
	s.AllowWritePath("/private/tmp")
	s.AllowWritePath("/private/var/tmp")
	s.AllowWrite("^/private/var/folders/[^/]+/[^/]+/[C,T]/", Regex)
	if s.Env.Temp != "" {
		s.AllowWritePath(s.Env.Temp)
	}
}

// AllowWriteXcode: Xcode projects expect their cache and archive folders.
func (s *Sandbox) AllowWriteXcode() {
	for _, p := range homeWritePaths(s.Env.Home) {
		s.AllowWritePath(p)
	}
	s.AllowWrite("^/private/var/folders/[^/]+/[^/]+/T/xcrun_db(-[^/]+)?$", Regex)
}

func (s *Sandbox) AllowCVS() { s.AllowWritePath(filepath.Join(s.Env.Home, ".cvspass")) }

func (s *Sandbox) AllowFossil() {
	s.AllowWritePath(filepath.Join(s.Env.Home, ".fossil"))
	s.AllowWritePath(filepath.Join(s.Env.Home, ".fossil-journal"))
}

func seatbeltQuote(p string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(p)
}

// profile is the Seatbelt profile (Homebrew's SEATBELT_ERB).
func (s *Sandbox) profile() string {
	network := !s.deniesAllNetwork()
	var b strings.Builder
	b.WriteString("(version 1)\n(debug deny) ; log all denied operations to /var/log/system.log\n")
	b.WriteString("(deny network-outbound (to unix-socket))\n")
	if network {
		b.WriteString(`(allow network-outbound (to unix-socket (path-literal "/private/var/run/mDNSResponder")))` + "\n")
	}
	for _, r := range s.rules {
		b.WriteString("(")
		b.WriteString(map[bool]string{true: "allow", false: "deny"}[r.allow])
		b.WriteString(" " + r.op)
		if r.allow && r.op == "network*" {
			b.WriteString(" network-outbound")
		}
		if r.path != "" {
			switch r.typ {
			case Regex:
				b.WriteString(` (regex #"` + r.path + `")`)
			case Subpath:
				b.WriteString(` (subpath "` + seatbeltQuote(r.path) + `")`)
			default:
				b.WriteString(` (literal "` + seatbeltQuote(r.path) + `")`)
			}
		}
		if r.modifier != "" {
			b.WriteString(" (with " + r.modifier + ")")
		}
		b.WriteString(")\n")
	}
	b.WriteString(`(allow file-write*
    (literal "/dev/ptmx")
    (literal "/dev/dtracehelper")
    (literal "/dev/null")
    (literal "/dev/random")
    (literal "/dev/zero")
    (regex #"^/dev/fd/[0-9]+$")
    (regex #"^/dev/tty[a-z0-9]*$")
    )
(deny file-write*) ; deny non-allowlist file write operations
(deny file-write-setugid) ; deny non-allowlist file write SUID/SGID operations
(deny file-write-mode) ; deny non-allowlist file write mode operations
(deny mach-lookup)
(allow mach-lookup
    (xpc-service-name "com.apple.MTLCompilerService")
    (global-name "com.apple.mobileassetd.v2")
    (global-name "com.apple.sysmond")
    (global-name "com.apple.lsd.mapdb")
    (global-name "com.apple.bsd.dirhelper")
    (global-name "com.apple.system.opendirectoryd.libinfo")
    (global-name "com.apple.system.opendirectoryd.membership")
    (global-name "com.apple.PowerManagement.control")
    (global-name "com.apple.SecurityServer")
    (global-name "com.apple.networkd")
    (global-name "com.apple.ocspd")
    (global-name "com.apple.trustd.agent")
`)
	if network {
		b.WriteString("    (global-name \"com.apple.trustd\")\n    (global-name \"com.apple.TrustEvaluationAgent\")\n")
	}
	b.WriteString(`    (global-name "com.apple.SystemConfiguration.DNSConfiguration")
    (global-name "com.apple.SystemConfiguration.configd")
    )
(deny lsopen)
(deny appleevent-send)
(allow process-exec
    (literal "/bin/ps")
    (with no-sandbox)
    ) ; allow certain processes running without sandbox
(allow default) ; allow everything else
`)
	return b.String()
}

func (s *Sandbox) command(argv, env []string, dir, tmpdir string) (path string, args, outEnv []string, cleanup func(), err error) {
	return sandboxExec, append([]string{sandboxExec, "-p", s.profile()}, argv...), env, func() {}, nil
}

// recordLog keeps the kernel's denials since start in Logfile (and shows
// them, verbosely, after a failure), as record_sandbox_log does.
func (s *Sandbox) recordLog(start time.Time, failed, verbose bool) {
	time.Sleep(100 * time.Millisecond) // let syslog catch up
	since := strconv.FormatInt(start.Unix(), 10)
	out, err := exec.Command("syslog", "-F", "$((Time)(local)) $(Sender)[$(PID)]: $(Message)",
		"-k", "Time", "ge", since, "-k", "Message", "S", "deny", "-k", "Sender", "kernel",
		"-o", "-k", "Time", "ge", since, "-k", "Message", "S", "deny", "-k", "Sender", "sandboxd").Output()
	if err != nil {
		return
	}
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		if l != "" && !(strings.Contains(l, "Python(") && strings.Contains(l, "deny file-write") && strings.HasSuffix(l, "pyc")) {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return
	}
	logs := strings.Join(lines, "\n") + "\n"
	if s.Logfile != "" {
		_ = os.WriteFile(s.Logfile, []byte(logs+"\nWe use time to filter sandbox log. Therefore, unrelated logs may be recorded.\n"), 0o644)
	}
	if failed && verbose {
		fmt.Printf("==> Sandbox Log\n%s", logs)
	}
}

// terminalIoctl makes a PTY the controlling terminal (TIOCSCTTY).
const terminalIoctl = 0x20007461

// openPTY opens a pseudo-terminal pair (posix_openpt, grantpt, unlockpt).
func OpenPTY() (master, worker *os.File, err error) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	if err := ioctl(m.Fd(), 0x20007454 /* TIOCPTYGRANT */, 0); err != nil {
		m.Close()
		return nil, nil, err
	}
	if err := ioctl(m.Fd(), 0x20007452 /* TIOCPTYUNLK */, 0); err != nil {
		m.Close()
		return nil, nil, err
	}
	var name [128]byte
	if err := ioctl(m.Fd(), 0x40807453 /* TIOCPTYGNAME */, uintptr(unsafe.Pointer(&name[0]))); err != nil {
		m.Close()
		return nil, nil, err
	}
	n := 0
	for n < len(name) && name[n] != 0 {
		n++
	}
	w, err := os.OpenFile(string(name[:n]), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		m.Close()
		return nil, nil, err
	}
	return m, w, nil
}

const (
	ioctlGetWinsize = 0x40087468
	ioctlSetWinsize = 0x80087467
	ioctlIsTerminal = 0x40487413 // TIOCGETA
)
