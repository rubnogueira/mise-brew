package sandbox

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"syscall"
	"time"
	"unsafe"
)

// Linux: Landlock restricts writes (and reads, when $HOME is hidden), and
// a seccomp filter denies network sockets, as `mise exec --deny-*` does.
// A Go process cannot apply either between fork and exec, so the command
// is started through mise-brew itself (HelperArg), which restricts its own
// thread and then execs the command; everything the command starts
// inherits the restrictions.

// HelperArg is the first argument of mise-brew's re-exec as the sandbox
// launcher; Main must call RunHelper for it before anything else.
const HelperArg = "__misebrew-sandbox"

const helperEnv = "MISEBREW_SANDBOX_SPEC"

// Landlock UAPI (include/uapi/linux/landlock.h).
const (
	sysLandlockCreateRuleset = 444
	sysLandlockAddRule       = 445
	sysLandlockRestrictSelf  = 446
	landlockRulePathBeneath  = 1
	createRulesetVersion     = 1

	fsExecute     = 0x0001
	fsWriteFile   = 0x0002
	fsReadFile    = 0x0004
	fsReadDir     = 0x0008
	fsRemoveDir   = 0x0010
	fsRemoveFile  = 0x0020
	fsMakeChar    = 0x0040
	fsMakeDir     = 0x0080
	fsMakeReg     = 0x0100
	fsMakeSock    = 0x0200
	fsMakeFifo    = 0x0400
	fsMakeBlock   = 0x0800
	fsMakeSym     = 0x1000
	fsRefer       = 0x2000
	fsTruncate    = 0x4000
	fsIoctlDev    = 0x8000
	fsResolveUnix = 0x10000

	netBindTCP              = 0x01
	netConnectTCP           = 0x02
	netBindUDP              = 0x04
	netConnectSendUDP       = 0x08
	scopeAbstractUnixSocket = 0x01

	writeAccessFS     = fsWriteFile | fsRemoveDir | fsRemoveFile | fsMakeChar | fsMakeDir | fsMakeReg | fsMakeSock | fsMakeFifo | fsMakeBlock | fsMakeSym
	fileWriteAccessFS = fsWriteFile | fsTruncate
	fileReadAccessFS  = fsExecute | fsReadFile
	readAccessFS      = fileReadAccessFS | fsReadDir

	minimumABI = 2 // cross-directory renames and links
)

type spec struct {
	Argv      []string          `json:"argv"`
	Env       []string          `json:"env"`
	Dir       string            `json:"dir"`
	Writable  map[string]bool   `json:"writable"` // path → is a directory rule
	Readable  []string          `json:"readable"` // empty: reads are not restricted
	DenyRead  bool              `json:"deny_read"`
	DenyNet   bool              `json:"deny_net"`
	SocketDir string            `json:"socket_dir"`
	Extra     map[string]string `json:"extra,omitempty"`
}

var abiVersion = func() int {
	v, _, errno := syscall.Syscall(sysLandlockCreateRuleset, 0, 0, createRulesetVersion)
	if errno != 0 {
		return -int(errno)
	}
	return int(v)
}()

// Available reports whether the kernel's Landlock can sandbox builds, and
// why not.
func Available() (bool, string) {
	switch {
	case os.Getenv("HOMEBREW_NO_SANDBOX_LINUX") != "":
		return false, "Landlock cannot be used because Linux sandboxing is disabled."
	case abiVersion == -int(syscall.ENOSYS):
		return false, "Landlock is not supported by this Linux kernel."
	case abiVersion == -int(syscall.EOPNOTSUPP):
		return false, "Landlock is disabled by this Linux kernel."
	case abiVersion < 0:
		return false, "Landlock is not available."
	case abiVersion < minimumABI:
		return false, fmt.Sprintf("Landlock ABI %d or later is required; found ABI %d.", minimumABI, abiVersion)
	}
	return true, ""
}

// FullWriteIsolation is false: Landlock can't restrict chmod, chown,
// extended attributes or timestamps.
func FullWriteIsolation() bool { return false }

func homeWritePaths(string) []string { return nil }

// AllowWriteSystemTemp lets the command write /tmp, /var/tmp and HOMEBREW_TEMP.
func (s *Sandbox) AllowWriteSystemTemp() {
	s.AllowWritePath("/tmp")
	s.AllowWritePath("/var/tmp")
	if s.Env.Temp != "" {
		s.AllowWritePath(s.Env.Temp)
	}
}

func (s *Sandbox) AllowWriteXcode() {}

func (s *Sandbox) AllowCVS() {
	if p := filepath.Join(s.Env.Home, ".cvspass"); exists(p) {
		s.AllowWrite(p, Literal)
	}
}

func (s *Sandbox) AllowFossil() {
	for _, f := range []string{".fossil", ".fossil-journal"} {
		if p := filepath.Join(s.Env.Home, f); exists(p) {
			s.AllowWrite(p, Literal)
		}
	}
}

// command turns argv into the launcher's command line: mise-brew re-run
// as HelperArg with the rules in its environment. It creates writable
// paths that don't exist yet (Landlock rules need them); cleanup removes
// the directories it created if they are still empty.
func (s *Sandbox) command(argv, env []string, dir, tmpdir string) (path string, args, outEnv []string, cleanup func(), err error) {
	sp := spec{Argv: argv, Env: env, Dir: dir, Writable: map[string]bool{}, SocketDir: tmpdir}
	var created []string
	for _, r := range s.rules {
		if !r.allow || len(r.op) < 10 || r.op[:10] != "file-write" || r.path == "" {
			continue
		}
		if r.typ == Regex {
			return "", nil, nil, nil, fmt.Errorf("Linux sandbox does not support regex path filters: %s", r.path)
		}
		sp.Writable[r.path] = sp.Writable[r.path] || r.typ == Subpath
	}
	sp.Writable[os.DevNull] = false
	sp.Writable[tmpdir] = true
	for p, isDir := range sp.Writable {
		if exists(p) {
			continue
		}
		if isDir {
			var first string
			for d := p; !exists(d) && d != "/"; d = filepath.Dir(d) {
				first = d
			}
			if err := os.MkdirAll(p, 0o755); err == nil && first != "" {
				for d := p; ; d = filepath.Dir(d) {
					created = append(created, d)
					if d == first {
						break
					}
				}
			}
		} else {
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			if f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
				f.Close()
			}
		}
	}
	cleanup = func() {
		for _, d := range created {
			_ = os.Remove(d) // only if empty
		}
	}
	denied := s.deniedReadPaths()
	sp.DenyRead = len(denied) > 0
	if sp.DenyRead {
		sp.Readable = s.readablePaths(denied)
	}
	sp.DenyNet = s.deniesAllNetwork()
	self, err := os.Executable()
	if err != nil {
		cleanup()
		return "", nil, nil, nil, err
	}
	js, err := json.Marshal(sp)
	if err != nil {
		cleanup()
		return "", nil, nil, nil, err
	}
	return self, []string{self, HelperArg}, append(os.Environ(), helperEnv+"="+string(js)), cleanup, nil
}

// deniedReadPaths are the existing paths of read deny rules.
func (s *Sandbox) deniedReadPaths() []string {
	var out []string
	for _, p := range s.paths(false, "file-read") {
		if exists(p) {
			out = append(out, p)
		}
	}
	return out
}

// readablePaths is everything under / except the denied paths: the
// allowed read paths plus each top-level entry, descending into the ones
// that contain a denied path.
func (s *Sandbox) readablePaths(denied []string) []string {
	for _, d := range denied {
		if d == "/" {
			return nil
		}
	}
	var out []string
	for _, p := range s.paths(true, "file-read") {
		if exists(p) {
			out = append(out, p)
		}
	}
	var add func(p string)
	add = func(p string) {
		for _, d := range denied {
			if d == p {
				return
			}
		}
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 {
			return
		}
		contains := false
		for _, d := range denied {
			if within(d, p) {
				contains = true
			}
		}
		if fi.IsDir() && contains {
			entries, err := os.ReadDir(p)
			if err != nil {
				return
			}
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			sort.Strings(names)
			for _, n := range names {
				add(filepath.Join(p, n))
			}
			return
		}
		out = append(out, p)
	}
	add("/")
	return out
}

// RunHelper is the sandbox launcher: it restricts this thread with the
// rules in its environment and execs the command. It does not return.
func RunHelper() {
	runtime.LockOSThread()
	var sp spec
	if err := json.Unmarshal([]byte(os.Getenv(helperEnv)), &sp); err != nil || len(sp.Argv) == 0 {
		fmt.Fprintln(os.Stderr, "Error: the sandbox launcher was started without a command")
		os.Exit(1)
	}
	if err := apply(sp); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if sp.Dir != "" {
		if err := os.Chdir(sp.Dir); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
	}
	prog := sp.Argv[0]
	if !filepath.IsAbs(prog) {
		if p := lookPath(prog, sp.Env); p != "" {
			prog = p
		}
	}
	err := syscall.Exec(prog, sp.Argv, sp.Env)
	fmt.Fprintf(os.Stderr, "Error: %s: %v\n", sp.Argv[0], err)
	if errors.Is(err, syscall.ENOENT) {
		os.Exit(127)
	}
	os.Exit(126)
}

func lookPath(name string, env []string) string {
	path := ""
	for _, kv := range env {
		if len(kv) > 5 && kv[:5] == "PATH=" {
			path = kv[5:]
		}
	}
	for _, d := range filepath.SplitList(path) {
		p := filepath.Join(d, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

func apply(sp spec) error {
	abi := abiVersion
	if abi < minimumABI {
		_, reason := Available()
		return errors.New(reason)
	}
	allowedWrite := uint64(writeAccessFS | fsRefer)
	if abi >= 3 {
		allowedWrite |= fsTruncate
	}
	handled := allowedWrite
	if abi >= 5 {
		handled |= fsIoctlDev // denies device ioctls on files opened inside
	}
	if sp.DenyRead {
		handled |= readAccessFS
	}
	if sp.DenyNet && abi >= 9 {
		handled |= fsResolveUnix
	}
	attr := []uint64{handled}
	if sp.DenyNet && abi >= 4 {
		net := uint64(netBindTCP | netConnectTCP)
		if abi >= 10 {
			net |= netBindUDP | netConnectSendUDP
		}
		attr = append(attr, net)
		if abi >= 6 {
			attr = append(attr, scopeAbstractUnixSocket)
		}
	}
	buf := make([]byte, 8*len(attr))
	for i, v := range attr {
		binary.LittleEndian.PutUint64(buf[8*i:], v)
	}
	fd, _, errno := syscall.Syscall(sysLandlockCreateRuleset, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
	if errno != 0 {
		return fmt.Errorf("landlock_create_ruleset: %v", errno)
	}
	defer syscall.Close(int(fd))
	addRule := func(path string, access uint64) error {
		if access == 0 {
			return nil
		}
		pfd, err := syscall.Open(path, 0x200000 /* O_PATH */ |syscall.O_CLOEXEC, 0)
		if err != nil {
			if errors.Is(err, syscall.ENOENT) {
				return nil
			}
			return fmt.Errorf("open %s: %v", path, err)
		}
		defer syscall.Close(pfd)
		var rule [12]byte // packed: __u64 allowed_access, __s32 parent_fd
		binary.LittleEndian.PutUint64(rule[0:], access)
		binary.LittleEndian.PutUint32(rule[8:], uint32(int32(pfd)))
		if _, _, errno := syscall.Syscall6(sysLandlockAddRule, fd, landlockRulePathBeneath, uintptr(unsafe.Pointer(&rule[0])), 0, 0, 0); errno != 0 {
			return fmt.Errorf("landlock_add_rule %s: %v", path, errno)
		}
		return nil
	}
	// PTYs, /dev/full, POSIX shared memory and message queues
	pty := uint64(fsWriteFile)
	if abi >= 5 {
		pty |= fsIoctlDev
	}
	if sp.DenyRead {
		pty |= fsReadFile
	}
	mq := allowedWrite
	if sp.DenyRead {
		mq |= fsReadFile
	}
	for path, access := range map[string]uint64{
		"/dev/full": fileWriteAccessFS, "/dev/mqueue": mq, "/dev/ptmx": pty, "/dev/pts": pty, "/dev/shm": allowedWrite, "/dev/tty": pty,
	} {
		if exists(path) {
			if err := addRule(path, access&handled); err != nil {
				return err
			}
		}
	}
	if sp.DenyNet && abi >= 9 && sp.SocketDir != "" {
		if err := addRule(sp.SocketDir, fsResolveUnix); err != nil {
			return err
		}
	}
	for _, p := range sp.Readable {
		access := uint64(fileReadAccessFS)
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			access = readAccessFS
		}
		if err := addRule(p, access); err != nil {
			return err
		}
	}
	for p := range sp.Writable {
		fi, err := os.Stat(p)
		isDir := err != nil || fi.IsDir()
		access := allowedWrite
		if !isDir {
			access &= fileWriteAccessFS
		}
		if sp.DenyRead { // what may be written may be read
			if isDir {
				access |= readAccessFS
			} else {
				access |= fileReadAccessFS
			}
		}
		if err := addRule(p, access&handled); err != nil {
			return err
		}
	}
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, 38 /* PR_SET_NO_NEW_PRIVS */, 1, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("prctl: %v", errno)
	}
	if sp.DenyNet {
		if err := denyNetwork(); err != nil {
			return err
		}
	}
	if _, _, errno := syscall.Syscall(sysLandlockRestrictSelf, fd, 0, 0); errno != 0 {
		return fmt.Errorf("landlock_restrict_self: %v", errno)
	}
	return nil
}

// denyNetwork installs mise's seccomp filter: socket(2) for the IPv4,
// IPv6 and packet families and io_uring fail with EACCES; Unix sockets
// still work.
func denyNetwork() error {
	var arch, sysSocket uint32
	switch runtime.GOARCH {
	case "amd64":
		arch, sysSocket = 0xC000003E, 41
	case "arm64":
		arch, sysSocket = 0xC00000B7, 198
	default:
		return nil
	}
	const (
		ldAbs   = 0x20 // BPF_LD | BPF_W | BPF_ABS
		jeq     = 0x15 // BPF_JMP | BPF_JEQ | BPF_K
		ret     = 0x06 // BPF_RET | BPF_K
		allow   = 0x7fff0000
		errnoEA = 0x00050000 | uint32(syscall.EACCES)
	)
	type insn struct {
		code   uint16
		jt, jf uint8
		k      uint32
	}
	prog := []insn{
		{ldAbs, 0, 0, 4},       // 0: arch
		{jeq, 0, 9, arch},      // 1: another architecture → allow (11)
		{ldAbs, 0, 0, 0},       // 2: syscall number
		{jeq, 8, 0, 425},       // 3: io_uring_setup → deny (12)
		{jeq, 7, 0, 426},       // 4: io_uring_enter
		{jeq, 6, 0, 427},       // 5: io_uring_register
		{jeq, 0, 4, sysSocket}, // 6: not socket → allow (11)
		{ldAbs, 0, 0, 16},      // 7: socket's domain (args[0], low word)
		{jeq, 3, 0, 2},         // 8: AF_INET → deny
		{jeq, 2, 0, 10},        // 9: AF_INET6 → deny
		{jeq, 1, 0, 17},        // 10: AF_PACKET → deny
		{ret, 0, 0, allow},     // 11
		{ret, 0, 0, errnoEA},   // 12
	}
	type fprog struct {
		n      uint16
		filter *insn
	}
	p := fprog{n: uint16(len(prog)), filter: &prog[0]}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, 22 /* PR_SET_SECCOMP */, 2 /* SECCOMP_MODE_FILTER */, uintptr(unsafe.Pointer(&p))); errno != 0 {
		return fmt.Errorf("seccomp: %v", errno)
	}
	return nil
}

// terminalIoctl makes a PTY the controlling terminal (TIOCSCTTY).
const terminalIoctl = 0x540E

// recordLog: Landlock denials are not logged.
func (s *Sandbox) recordLog(time.Time, bool, bool) {}

// openPTY opens a pseudo-terminal pair.
func OpenPTY() (master, worker *os.File, err error) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	var unlock int32
	if err := ioctl(m.Fd(), 0x40045431 /* TIOCSPTLCK */, uintptr(unsafe.Pointer(&unlock))); err != nil {
		m.Close()
		return nil, nil, err
	}
	var n uint32
	if err := ioctl(m.Fd(), 0x80045430 /* TIOCGPTN */, uintptr(unsafe.Pointer(&n))); err != nil {
		m.Close()
		return nil, nil, err
	}
	w, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		m.Close()
		return nil, nil, err
	}
	return m, w, nil
}

const (
	ioctlGetWinsize = 0x5413
	ioctlSetWinsize = 0x5414
	ioctlIsTerminal = 0x5401 // TCGETS
)
