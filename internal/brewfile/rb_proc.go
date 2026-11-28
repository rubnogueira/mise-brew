package brewfile

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rubnogueira/mise-brew/internal/sandbox"
)

// Background processes for formula code (formula_build.rb): Kernel#spawn,
// fork { exec ... }, Process.kill/wait, IO.popen, Open3 and PTY.spawn. Each
// process and each pipe end gets a number the Ruby side holds.

type mbProc struct {
	cmd    *exec.Cmd
	done   chan struct{}
	status int64
}

// mbIO is a pipe end. A reader's data arrives through ch from a goroutine,
// so reads can time out (IO#expect).
type mbIO struct {
	w    io.WriteCloser
	ch   chan []byte
	buf  []byte
	eof  bool
	c    []io.Closer
	file *os.File // an IO.pipe end: what a spawned command can be handed
	pty  bool     // a PTY's master: its end is Errno::EIO, as on Linux
}

func readerIO(r io.Reader, closers ...io.Closer) *mbIO {
	f := &mbIO{ch: make(chan []byte, 16), c: closers}
	go func() {
		defer close(f.ch)
		for {
			b := make([]byte, 4096)
			n, err := r.Read(b)
			if n > 0 {
				f.ch <- b[:n]
			}
			if err != nil {
				return
			}
		}
	}()
	return f
}

// fill waits for more data (at most timeout, if positive), letting other
// threads run meanwhile; false on timeout.
func (in *rbInterp) fill(f *mbIO, timeout time.Duration) bool {
	if f.eof || f.ch == nil {
		f.eof = true
		return true
	}
	var tc <-chan time.Time
	if timeout > 0 {
		tc = time.After(timeout)
	}
	var b []byte
	got, ok := false, false
	in.blocking(func() {
		select {
		case b, ok = <-f.ch:
			got = true
		case <-tc:
		}
	})
	if !got {
		return false
	}
	if !ok {
		f.eof = true
	} else {
		f.buf = append(f.buf, b...)
	}
	return true
}

func (f *mbIO) take(n int) string {
	n = min(n, len(f.buf))
	s := string(f.buf[:n])
	f.buf = f.buf[n:]
	return s
}

func (in *rbInterp) procTable() {
	if in.procs == nil {
		in.procs = map[int64]*mbProc{}
		in.ios = map[int64]*mbIO{}
	}
}

func (in *rbInterp) newIO(io *mbIO) int64 {
	in.nextIO++
	in.ios[in.nextIO] = io
	return in.nextIO
}

// mbSpawn is __mb_spawn(argv, env, opts): opts "in", "out", "err" are a
// path, "null", "pipe", "inherit" or (err only) "out"; "chdir"; "pgroup";
// "pty" runs the command on a pseudo-terminal (through script(1)). Returns
// [pid, stdin io, stdout io, stderr io] (nil where not piped).
func (in *rbInterp) mbSpawn(args []rbValue, line int) rbValue {
	in.procTable()
	var argv []string
	for _, a := range flatten(toArray(args[0]), -1) {
		argv = append(argv, in.toS(a))
	}
	if len(argv) == 0 {
		in.raise("ArgumentError", line, "wrong number of arguments (given 0, expected 1+)")
	}
	opt := func(k string) string {
		if h, ok := args[2].(*rbHash); ok {
			if v, ok := h.get(k); ok && v != nil {
				return in.toS(v)
			}
		}
		return ""
	}
	usePTY := opt("pty") != ""
	var cmd *exec.Cmd
	if len(argv) == 1 && strings.ContainsAny(argv[0], " |&;<>()$`\\\"'*?[#~=%\n") {
		cmd = exec.Command("/bin/sh", "-c", argv[0])
	} else {
		cmd = exec.Command(argv[0], argv[1:]...)
	}
	env := in.environ()
	if h, ok := args[1].(*rbHash); ok {
		for i, k := range h.keys {
			key := in.toS(k)
			var kept []string
			for _, kv := range env {
				if !strings.HasPrefix(kv, key+"=") {
					kept = append(kept, kv)
				}
			}
			env = kept
			if h.vals[i] != nil {
				env = append(env, key+"="+in.toS(h.vals[i]))
			}
		}
	}
	cmd.Env = env
	if p := lookPathIn(cmd.Args[0], env); p != "" {
		cmd.Path, cmd.Err = p, nil
	} else if !strings.Contains(cmd.Args[0], "/") {
		in.raise("Errno::ENOENT", line, "No such file or directory - %s", cmd.Args[0])
	}
	cmd.Dir = in.workdir()
	if d := opt("chdir"); d != "" {
		cmd.Dir = in.resolve(d)
	}
	if opt("pgroup") != "" {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	out := &rbArray{v: []rbValue{nil, nil, nil, nil}}
	var closeAfterStart []io.Closer
	if usePTY {
		// PTY.spawn: the command's terminal is a pseudo-terminal of its
		// own, in a new session, as Ruby's
		master, worker, err := sandbox.OpenPTY()
		if err != nil {
			in.raise("RuntimeError", line, "can't get a pseudo-terminal: %v", err)
		}
		sandbox.SetWinsize(master, 24, 80)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = worker, worker, worker
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
		if err := cmd.Start(); err != nil {
			master.Close()
			worker.Close()
			in.raise("Errno::ENOENT", line, "No such file or directory - %s", argv[0])
		}
		worker.Close()
		wfd, err := syscall.Dup(int(master.Fd()))
		if err != nil {
			in.raise("RuntimeError", line, "%v", err)
		}
		writer := os.NewFile(uintptr(wfd), "pty-writer")
		r := readerIO(master, master)
		r.pty, r.file = true, master
		out.v[2] = in.newIO(r)
		out.v[1] = in.newIO(&mbIO{w: writer, eof: true, file: writer})
		return in.trackProc(cmd, out)
	}
	file := func(spec string, write bool) *os.File {
		var f *os.File
		var err error
		if id, ok := strings.CutPrefix(spec, "io:"); ok { // an IO.pipe end
			n, _ := strconv.ParseInt(id, 10, 64)
			if p := in.ios[n]; p != nil && p.file != nil {
				return p.file
			}
			in.raise("NotImplementedError", line, "mise-brew can only redirect a process into an IO.pipe end")
		}
		switch {
		case spec == "null":
			f, err = os.OpenFile(os.DevNull, os.O_RDWR, 0)
		case write:
			f, err = os.OpenFile(in.resolve(spec), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		default:
			f, err = os.Open(in.resolve(spec))
		}
		in.fsErr(line, err)
		closeAfterStart = append(closeAfterStart, f)
		return f
	}
	switch s := opt("in"); s {
	case "", "inherit":
	case "pipe":
		w, err := cmd.StdinPipe()
		in.fsErr(line, err)
		out.v[1] = in.newIO(&mbIO{w: w})
	default:
		cmd.Stdin = file(s, false)
	}
	switch s := opt("out"); s {
	case "inherit":
		cmd.Stdout = in.stdout
	case "", "pipe":
		if s == "" {
			cmd.Stdout = in.stdout
			break
		}
		r, err := cmd.StdoutPipe()
		in.fsErr(line, err)
		out.v[2] = in.newIO(readerIO(r))
	default:
		cmd.Stdout = file(s, true)
	}
	switch s := opt("err"); s {
	case "", "inherit":
		cmd.Stderr = in.stderr
	case "out":
		cmd.Stderr = cmd.Stdout
		if out.v[2] != nil { // 2>&1 into the stdout pipe
			cmd.Stdout = nil
			pr, pw, err := os.Pipe()
			in.fsErr(line, err)
			cmd.Stdout, cmd.Stderr = pw, pw
			in.ios[out.v[2].(int64)] = readerIO(pr, pr)
			closeAfterStart = append(closeAfterStart, pw)
		}
	case "pipe":
		r, err := cmd.StderrPipe()
		in.fsErr(line, err)
		out.v[3] = in.newIO(readerIO(r))
	default:
		cmd.Stderr = file(s, true)
	}
	// IO.pipe ends the command keeps (`io => io`), at the same descriptor
	// number as here, so `-displayfd #{io.fileno}` names it
	for _, id := range strings.Fields(strings.ReplaceAll(opt("keep"), ",", " ")) {
		n, _ := strconv.ParseInt(id, 10, 64)
		p := in.ios[n]
		if p == nil || p.file == nil {
			in.raise("NotImplementedError", line, "mise-brew can only pass IO.pipe ends to a process")
		}
		fd := int(p.file.Fd())
		for len(cmd.ExtraFiles) < fd-2 {
			cmd.ExtraFiles = append(cmd.ExtraFiles, nil)
		}
		cmd.ExtraFiles[fd-3] = p.file
	}
	if err := cmd.Start(); err != nil {
		in.raise("Errno::ENOENT", line, "No such file or directory - %s", argv[0])
	}
	for _, c := range closeAfterStart {
		c.Close()
	}
	return in.trackProc(cmd, out)
}

// trackProc records a started command and fills in its pid.
func (in *rbInterp) trackProc(cmd *exec.Cmd, out *rbArray) rbValue {
	p := &mbProc{cmd: cmd, done: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		var ee *exec.ExitError
		switch {
		case err == nil:
		case errors.As(err, &ee):
			p.status = int64(ee.ExitCode())
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				p.status = 128 + int64(ws.Signal())
			}
		default:
			p.status = 127
		}
		close(p.done)
	}()
	pid := int64(cmd.Process.Pid)
	in.procs[pid] = p
	in.lastPid = pid
	out.v[0] = pid
	return out
}

var signals = map[string]syscall.Signal{
	"HUP": syscall.SIGHUP, "INT": syscall.SIGINT, "QUIT": syscall.SIGQUIT, "KILL": syscall.SIGKILL,
	"TERM": syscall.SIGTERM, "USR1": syscall.SIGUSR1, "USR2": syscall.SIGUSR2, "STOP": syscall.SIGSTOP,
	"CONT": syscall.SIGCONT, "ALRM": syscall.SIGALRM, "PIPE": syscall.SIGPIPE, "CHLD": syscall.SIGCHLD,
	"WINCH": syscall.SIGWINCH, "EXIT": 0,
}

// mbProcOp is __mb_proc(op, pid, arg): "kill" (arg: signal), "wait" (arg:
// true = don't block; returns the exit status, nil if still running),
// "alive".
func (in *rbInterp) mbProcOp(args []rbValue, line int) rbValue {
	in.procTable()
	op := in.toS(args[0])
	var pid int64
	if len(args) > 1 {
		if n, ok := args[1].(int64); ok {
			pid = n
		} else if args[1] == nil {
			pid = in.lastPid
		}
	}
	switch op {
	case "kill":
		var sig syscall.Signal
		switch s := args[2].(type) {
		case int64:
			sig = syscall.Signal(s)
		default:
			name := strings.TrimPrefix(strings.TrimPrefix(in.toS(s), "-"), "SIG")
			v, ok := signals[name]
			if !ok {
				in.raise("ArgumentError", line, "unsupported signal 'SIG%s'", name)
			}
			sig = v
			if strings.HasPrefix(in.toS(s), "-") {
				pid = -pid
			}
		}
		if err := syscall.Kill(int(pid), sig); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				in.raise("Errno::ESRCH", line, "No such process")
			}
			in.raise("Errno::EPERM", line, "Operation not permitted")
		}
		return int64(1)
	case "wait":
		p := in.procs[pid]
		nohang := len(args) > 2 && truthy(args[2])
		if p == nil {
			if pid == 0 || pid == -1 {
				p = in.procs[in.lastPid]
			}
			if p == nil {
				in.raise("Errno::ECHILD", line, "No child processes")
			}
		}
		if nohang {
			select {
			case <-p.done:
			default:
				return nil
			}
		} else {
			limit, finished := in.waitLimit(), true
			in.blocking(func() {
				if limit == 0 {
					<-p.done
					return
				}
				select {
				case <-p.done:
				case <-time.After(limit):
					finished = false
				}
			})
			if !finished {
				in.expired(line)
			}
		}
		in.gvars["$?"] = &rbStatus{int(p.status)}
		return p.status
	case "alive":
		if p := in.procs[pid]; p != nil {
			select {
			case <-p.done:
				return false
			default:
				return true
			}
		}
		return syscall.Kill(int(pid), 0) == nil
	case "clock":
		return float64(time.Now().UnixNano()) / 1e9
	case "status": // (code): $? as a process that exited with code
		code, _ := args[1].(int64)
		in.gvars["$?"] = &rbStatus{int(code)}
		in.gvars["$CHILD_STATUS"] = in.gvars["$?"]
		return nil
	}
	in.raise("ArgumentError", line, "unknown __mb_proc operation %q", op)
	return nil
}

// mbIOOp is __mb_io(op, id, arg) on a pipe end: "read" (arg: length or
// nil for all), "readpartial" (arg: maximum length), "gets", "write",
// "close", "close_write", "eof".
func (in *rbInterp) mbIOOp(args []rbValue, line int) rbValue {
	in.procTable()
	op := in.toS(args[0])
	id, _ := args[1].(int64)
	f := in.ios[id]
	if f == nil {
		in.raise("IOError", line, "closed stream")
	}
	timeout := func(i int) time.Duration {
		if len(args) > i {
			switch t := args[i].(type) {
			case int64:
				return time.Duration(t) * time.Second
			case float64:
				return time.Duration(t * float64(time.Second))
			}
		}
		return 0
	}
	switch op {
	case "read":
		if f.ch == nil {
			in.raise("IOError", line, "not opened for reading")
		}
		if len(args) > 2 && args[2] != nil {
			n, _ := args[2].(int64)
			for len(f.buf) < int(n) && !f.eof {
				if !in.fill(f, in.waitLimit()) {
					in.expired(line)
				}
			}
			if len(f.buf) == 0 && f.eof {
				return nil
			}
			return f.take(int(n))
		}
		for !f.eof {
			if !in.fill(f, in.waitLimit()) {
				in.expired(line)
			}
		}
		if f.pty && runtime.GOOS == "linux" {
			in.raise("Errno::EIO", line, "Input/output error") // read(2) on a PTY whose other end closed
		}
		return f.take(len(f.buf))
	case "readpartial": // (id, max length, timeout): nil on timeout
		n := int64(4096)
		if len(args) > 2 {
			if v, ok := args[2].(int64); ok {
				n = v
			}
		}
		if len(f.buf) == 0 && !f.eof {
			t, limit := timeout(3), in.waitLimit()
			if t == 0 || (limit > 0 && limit < t) {
				t = limit
			}
			if !in.fill(f, t) {
				if !in.deadline.IsZero() && time.Now().After(in.deadline) {
					in.expired(line)
				}
				return nil
			}
		}
		if len(f.buf) == 0 && f.eof {
			if f.pty && runtime.GOOS == "linux" {
				in.raise("Errno::EIO", line, "Input/output error")
			}
			in.raise("EOFError", line, "end of file reached")
		}
		// what has already arrived comes too, as read(2) would return it
		for drained := false; !drained && !f.eof && len(f.buf) < int(n); {
			select {
			case b, ok := <-f.ch:
				if !ok {
					f.eof = true
				} else {
					f.buf = append(f.buf, b...)
				}
			default:
				drained = true
			}
		}
		return f.take(int(n))
	case "gets":
		for !f.eof && !strings.Contains(string(f.buf), "\n") {
			if !in.fill(f, in.waitLimit()) {
				in.expired(line)
			}
		}
		if len(f.buf) == 0 {
			return nil
		}
		if i := strings.IndexByte(string(f.buf), '\n'); i >= 0 {
			return f.take(i + 1)
		}
		return f.take(len(f.buf))
	case "write":
		if f.w == nil {
			in.raise("IOError", line, "not opened for writing")
		}
		s := in.toS(args[2])
		_, _ = io.WriteString(f.w, s)
		return int64(len(s))
	case "close_write":
		if f.w != nil {
			f.w.Close()
			f.w = nil
		}
		return nil
	case "close":
		if f.w != nil {
			f.w.Close()
		}
		for _, c := range f.c {
			c.Close()
		}
		delete(in.ios, id)
		return nil
	case "winsize": // (rows, columns) on a PTY
		if f.file != nil {
			rows, _ := args[2].(int64)
			cols, _ := args[3].(int64)
			sandbox.SetWinsize(f.file, uint16(rows), uint16(cols))
		}
		return nil
	case "fileno":
		if f.file != nil {
			return int64(f.file.Fd())
		}
		return id
	case "eof":
		if len(f.buf) == 0 && !f.eof && !in.fill(f, in.waitLimit()) {
			in.expired(line)
		}
		return len(f.buf) == 0 && f.eof
	}
	in.raise("ArgumentError", line, "unknown __mb_io operation %q", op)
	return nil
}

// reapProcs stops what formula code left running (a test's server).
func (in *rbInterp) reapProcs() {
	for _, p := range in.procs {
		select {
		case <-p.done:
			continue
		default:
		}
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-p.done:
		case <-time.After(2 * time.Second):
			_ = p.cmd.Process.Kill()
		}
	}
}
