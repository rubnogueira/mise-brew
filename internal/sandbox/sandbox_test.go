package sandbox

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The test binary is its own sandbox launcher (Linux re-execs it) and its
// own probe: "__probe-connect ADDR" exits 0 if it can connect, 3 if not.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == HelperArg {
		RunHelper()
	}
	if len(os.Args) > 2 && os.Args[1] == "__probe-connect" {
		if c, err := net.Dial("tcp", os.Args[2]); err == nil {
			c.Close()
			os.Exit(0)
		}
		os.Exit(3)
	}
	os.Exit(m.Run())
}

func newTestSandbox(t *testing.T) (*Sandbox, string) {
	t.Helper()
	if ok, why := Available(); !ok {
		t.Skip(why)
	}
	root := expandRealpath(t.TempDir())
	s := New(Env{Prefix: filepath.Join(root, "prefix"), Cache: filepath.Join(root, "cache"), Temp: filepath.Join(root, "tmp"),
		Home: filepath.Join(root, "home")})
	for _, d := range []string{s.Env.Prefix, s.Env.Cache, s.Env.Temp, s.Env.Home} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return s, root
}

func run(t *testing.T, s *Sandbox, script string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := s.Run([]string{"/bin/sh", "-c", script}, nil, RunOptions{Stdout: &out})
	return strings.ReplaceAll(out.String(), "\r\n", "\n"), err
}

func TestSandboxWrites(t *testing.T) {
	s, root := newTestSandbox(t)
	allowed, denied := filepath.Join(root, "allowed"), filepath.Join(root, "denied")
	_ = os.MkdirAll(denied, 0o755)
	if runtime.GOOS == "darwin" {
		// Seatbelt only filters paths; Linux creates a missing one to bind it
		_ = os.MkdirAll(allowed, 0o755)
	}
	s.AllowWritePath(allowed)
	out, err := run(t, s, `echo ok > "`+allowed+`/f" && echo tmp > "$TMPDIR/t" && cat "$TMPDIR/t" && test -t 1 && echo tty`)
	if err != nil || out != "tmp\ntty\n" {
		t.Fatalf("allowed writes: %q, %v", out, err)
	}
	if b, _ := os.ReadFile(filepath.Join(allowed, "f")); string(b) != "ok\n" {
		t.Errorf("allowed/f = %q", b)
	}
	if _, err := run(t, s, `echo no > "`+denied+`/f"`); err == nil {
		t.Error("a write outside the allowed paths succeeded")
	}
	if _, err := os.Stat(filepath.Join(denied, "f")); err == nil {
		t.Error("denied/f was written")
	}
}

func TestSandboxDeniesNetwork(t *testing.T) {
	s, _ := newTestSandbox(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	self, _ := os.Executable()
	probe := func() error {
		var out bytes.Buffer
		return s.Run([]string{self, "__probe-connect", l.Addr().String()}, nil, RunOptions{Stdout: &out})
	}
	if err := probe(); err != nil {
		t.Fatalf("connecting without a network rule: %v", err)
	}
	s.DenyAllNetwork()
	if err := probe(); ExitCode(err) != 3 {
		t.Errorf("connecting with the network denied: %v", err)
	}
}

func TestSandboxDeniesReadingHome(t *testing.T) {
	s, root := newTestSandbox(t)
	secret := filepath.Join(s.Env.Home, ".netrc")
	_ = os.WriteFile(secret, []byte("password"), 0o600)
	other := filepath.Join(root, "other.txt")
	_ = os.WriteFile(other, []byte("visible\n"), 0o644)
	s.DenyReadHome(false)
	out, err := run(t, s, `cat "`+other+`"; cat "`+secret+`" && echo leaked`)
	if strings.Contains(out, "password") || strings.Contains(out, "leaked") {
		t.Errorf("$HOME was readable: %q", out)
	}
	if !strings.Contains(out, "visible") {
		t.Errorf("other files were not readable: %q, %v", out, err)
	}
	if runtime.GOOS == "linux" && !strings.Contains(out, "ermission denied") {
		t.Logf("output: %q", out)
	}
}
