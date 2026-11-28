package sandbox

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// RunOptions are Sandbox#run's.
type RunOptions struct {
	Passthrough bool      // copy this terminal's input to the command
	RetainTmp   bool      // keep the sandbox's temporary directory
	Verbose     bool      // show the sandbox log after a failure (macOS)
	Stdout      io.Writer // where the command's terminal output goes (default os.Stdout)
}

// Run runs argv in the sandbox, in a pseudo-terminal of its own (so it
// can't reach this one), with its own temporary directory as HOMEBREW_TEMP
// and TMPDIR, and env (os.Environ() when nil) as its environment.
func (s *Sandbox) Run(argv, env []string, o RunOptions) error {
	if env == nil {
		env = os.Environ()
	}
	if o.Stdout == nil {
		o.Stdout = os.Stdout
	}
	base := s.Env.Temp
	if base == "" {
		base = os.TempDir()
	}
	_ = os.MkdirAll(base, 0o755)
	tmpdir, err := os.MkdirTemp(base, "sandbox")
	if err != nil {
		return err
	}
	tmpdir = expandRealpath(tmpdir)
	if !o.RetainTmp {
		defer os.RemoveAll(tmpdir)
	}
	for k, v := range s.sandboxEnvironment(tmpdir) {
		env = setEnv(env, k, v)
	}
	path, args, cmdEnv, cleanup, err := s.command(argv, env, tmpdir, tmpdir)
	if err != nil {
		return err
	}
	defer cleanup()
	master, worker, err := OpenPTY()
	if err != nil {
		return err
	}
	defer master.Close()
	cmd := &exec.Cmd{Path: path, Args: args, Env: cmdEnv, Dir: tmpdir, Stdin: worker, Stdout: worker, Stderr: worker,
		SysProcAttr: &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}}
	resize := func() {
		var ws [4]uint16
		if ioctl(os.Stdout.Fd(), ioctlGetWinsize, uintptr(unsafe.Pointer(&ws))) != nil || ws[0] == 0 {
			ws = [4]uint16{24, 80, 0, 0}
		}
		_ = ioctl(master.Fd(), ioctlSetWinsize, uintptr(unsafe.Pointer(&ws)))
	}
	resize()
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	go func() {
		for range winch {
			resize()
		}
	}()
	// this terminal goes raw (keeping output processing) while the
	// command's terminal is in front, as Homebrew's stty dance
	passthrough := o.Passthrough && isTerminal(os.Stdin)
	if passthrough {
		if state, err := stty("-g"); err == nil {
			if _, err := stty("raw", "-echo", "opost"); err == nil {
				defer stty(strings.TrimSpace(state))
			}
		}
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		worker.Close()
		return err
	}
	worker.Close()
	if passthrough {
		go func() { _, _ = io.Copy(master, os.Stdin) }()
	}
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(o.Stdout, master) // EIO once the command's side closes
		close(copied)
	}()
	err = cmd.Wait()
	select {
	case <-copied:
	case <-time.After(2 * time.Second): // a grandchild kept the terminal open
	}
	s.recordLog(start, err != nil, o.Verbose)
	return err
}

// ExitCode is a failed Run's exit status (-1 for other errors).
func ExitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func setEnv(env []string, k, v string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, k+"=") {
			out = append(out, kv)
		}
	}
	return append(out, k+"="+v)
}

// SetWinsize gives a PTY a window size (rows, columns).
func SetWinsize(f *os.File, rows, cols uint16) {
	ws := [4]uint16{rows, cols, 0, 0}
	_ = ioctl(f.Fd(), ioctlSetWinsize, uintptr(unsafe.Pointer(&ws)))
}

func ioctl(fd, req, arg uintptr) error {
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, arg); errno != 0 {
		return errno
	}
	return nil
}

func isTerminal(f *os.File) bool {
	var buf [256]byte
	return ioctl(f.Fd(), ioctlIsTerminal, uintptr(unsafe.Pointer(&buf[0]))) == nil
}

func stty(args ...string) (string, error) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	return string(out), err
}
