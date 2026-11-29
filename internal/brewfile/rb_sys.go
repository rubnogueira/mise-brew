package brewfile

import (
	"bytes"
	"debug/elf"
	"debug/macho"
	"math"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// System facts formula code asks for (formula_build.rb's Process, Etc,
// IO.pipe, Hardware::CPU and Utils.binary_linked_to_library?).

// mbSys is __mb_sys(op, ...): "uid", "euid", "gid", "egid", "pid", "ppid",
// "setsid"; "getpwuid"/"getpwnam"/"getgrgid"/"getgrnam" (key) → hash or
// nil; "pipe" → [reader io, writer io]; "cpu_flags" → the CPU's feature
// flags; "linked" (path) → the libraries a binary loads, as paths.
func (in *rbInterp) mbSys(args []rbValue, line int) rbValue {
	arg := func(i int) rbValue {
		if i < len(args) {
			return args[i]
		}
		return nil
	}
	switch in.toS(args[0]) {
	case "uid":
		return int64(os.Getuid())
	case "euid":
		return int64(os.Geteuid())
	case "gid":
		return int64(os.Getgid())
	case "egid":
		return int64(os.Getegid())
	case "pid":
		return int64(os.Getpid())
	case "ppid":
		return int64(os.Getppid())
	case "setsid":
		// the build's own process stays in its session; commands it
		// starts with pgroup: true get their own
		return int64(os.Getpid())
	case "getpwuid", "getpwnam":
		var u *user.User
		var err error
		if in.toS(args[0]) == "getpwuid" {
			id := int64(os.Getuid())
			if n, ok := arg(1).(int64); ok {
				id = n
			}
			u, err = user.LookupId(strconv.FormatInt(id, 10))
		} else {
			u, err = user.Lookup(in.toS(arg(1)))
		}
		if err != nil {
			return nil
		}
		h := newHash()
		uid, _ := strconv.Atoi(u.Uid)
		gid, _ := strconv.Atoi(u.Gid)
		h.set("name", u.Username)
		h.set("uid", int64(uid))
		h.set("gid", int64(gid))
		h.set("dir", u.HomeDir)
		h.set("gecos", u.Name)
		h.set("shell", loginShell(u.Username))
		h.set("passwd", "x")
		return h
	case "getgrgid", "getgrnam":
		var g *user.Group
		var err error
		if in.toS(args[0]) == "getgrgid" {
			id := int64(os.Getgid())
			if n, ok := arg(1).(int64); ok {
				id = n
			}
			g, err = user.LookupGroupId(strconv.FormatInt(id, 10))
		} else {
			g, err = user.LookupGroup(in.toS(arg(1)))
		}
		if err != nil {
			return nil
		}
		h := newHash()
		gid, _ := strconv.Atoi(g.Gid)
		h.set("name", g.Name)
		h.set("gid", int64(gid))
		h.set("mem", &rbArray{})
		h.set("passwd", "x")
		return h
	case "pipe":
		in.procTable()
		r, w, err := os.Pipe()
		in.fsErr(line, err)
		rd := readerIO(r, r)
		rd.file = r
		wr := &mbIO{w: w, eof: true, file: w}
		return &rbArray{v: []rbValue{in.newIO(rd), in.newIO(wr)}}
	case "cpu_flags":
		return stringsArray(cpuFlags())
	case "linked":
		return stringsArray(linkedLibraries(in.resolve(in.toS(arg(1)))))
	}
	in.raise("ArgumentError", line, "unknown __mb_sys operation %q", in.toS(args[0]))
	return nil
}

func stringsArray(ss []string) *rbArray {
	a := &rbArray{}
	for _, s := range ss {
		a.v = append(a.v, s)
	}
	return a
}

// loginShell is a user's shell from /etc/passwd, $SHELL for the current one.
func loginShell(name string) string {
	if data, err := os.ReadFile("/etc/passwd"); err == nil {
		for _, l := range strings.Split(string(data), "\n") {
			f := strings.Split(l, ":")
			if len(f) >= 7 && f[0] == name {
				return f[6]
			}
		}
	}
	return os.Getenv("SHELL")
}

// cpuFlags are the CPU's features, lower case (sse4_2, avx2, ...): from
// /proc/cpuinfo on Linux, sysctl on macOS.
func cpuFlags() []string {
	if data, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, l := range strings.Split(string(data), "\n") {
			k, v, ok := strings.Cut(l, ":")
			if ok && (strings.TrimSpace(k) == "flags" || strings.TrimSpace(k) == "Features") {
				return strings.Fields(v)
			}
		}
	}
	var flags []string
	for _, key := range []string{"machdep.cpu.features", "machdep.cpu.leaf7_features", "machdep.cpu.extfeatures"} {
		if out, err := exec.Command("sysctl", "-n", key).Output(); err == nil {
			for _, f := range strings.Fields(string(out)) {
				flags = append(flags, strings.ToLower(strings.ReplaceAll(f, ".", "_")))
			}
		}
	}
	return flags
}

// linkedLibraries are the shared libraries a binary loads, resolved the way
// the dynamic linker finds them (ELF: RUNPATH/RPATH with $ORIGIN, then the
// system directories; Mach-O: @rpath, @loader_path and @executable_path).
func linkedLibraries(path string) []string {
	if f, err := elf.Open(path); err == nil {
		defer f.Close()
		needed, _ := f.DynString(elf.DT_NEEDED)
		var dirs []string
		for _, tag := range []elf.DynTag{elf.DT_RUNPATH, elf.DT_RPATH} {
			if rp, _ := f.DynString(tag); len(rp) > 0 {
				for _, d := range strings.Split(strings.Join(rp, ":"), ":") {
					dirs = append(dirs, strings.ReplaceAll(strings.ReplaceAll(d, "${ORIGIN}", filepath.Dir(path)), "$ORIGIN", filepath.Dir(path)))
				}
			}
		}
		dirs = append(dirs, filepath.SplitList(os.Getenv("LD_LIBRARY_PATH"))...)
		dirs = append(dirs, "/lib64", "/usr/lib64", "/lib", "/usr/lib", "/lib/x86_64-linux-gnu", "/usr/lib/x86_64-linux-gnu",
			"/lib/aarch64-linux-gnu", "/usr/lib/aarch64-linux-gnu")
		var out []string
		for _, n := range needed {
			found := n
			if !strings.Contains(n, "/") {
				for _, d := range dirs {
					if p := filepath.Join(d, n); fileExists(p) {
						found = p
						break
					}
				}
			}
			out = append(out, found)
		}
		return out
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var files []*macho.File
	if ff, err := macho.NewFatFile(bytes.NewReader(data)); err == nil {
		for _, a := range ff.Arches {
			files = append(files, a.File)
		}
	} else if f, err := macho.NewFile(bytes.NewReader(data)); err == nil {
		files = append(files, f)
	}
	var out []string
	seen := map[string]bool{}
	for _, f := range files {
		var rpaths []string
		for _, l := range f.Loads {
			if rp, ok := l.(*macho.Rpath); ok {
				rpaths = append(rpaths, strings.ReplaceAll(strings.ReplaceAll(rp.Path, "@loader_path", filepath.Dir(path)), "@executable_path", filepath.Dir(path)))
			}
		}
		libs, _ := f.ImportedLibraries()
		for _, lib := range libs {
			found := strings.ReplaceAll(strings.ReplaceAll(lib, "@loader_path", filepath.Dir(path)), "@executable_path", filepath.Dir(path))
			if rest, ok := strings.CutPrefix(lib, "@rpath/"); ok {
				for _, rp := range rpaths {
					if p := filepath.Join(rp, rest); fileExists(p) {
						found = p
						break
					}
				}
			}
			if !seen[found] {
				seen[found] = true
				out = append(out, found)
			}
		}
	}
	return out
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// mathMethod is Ruby's Math module.
func mathMethod(name string, args []rbValue) (rbValue, bool) {
	f := func(i int) float64 {
		if i >= len(args) {
			return math.NaN()
		}
		switch v := args[i].(type) {
		case int64:
			return float64(v)
		case float64:
			return v
		}
		return math.NaN()
	}
	one := map[string]func(float64) float64{
		"sin": math.Sin, "cos": math.Cos, "tan": math.Tan, "asin": math.Asin, "acos": math.Acos, "atan": math.Atan,
		"sinh": math.Sinh, "cosh": math.Cosh, "tanh": math.Tanh, "sqrt": math.Sqrt, "cbrt": math.Cbrt, "exp": math.Exp,
		"log2": math.Log2, "log10": math.Log10, "erf": math.Erf, "erfc": math.Erfc, "gamma": math.Gamma,
	}
	if fn, ok := one[name]; ok {
		return fn(f(0)), true
	}
	switch name {
	case "log":
		if len(args) > 1 {
			return math.Log(f(0)) / math.Log(f(1)), true
		}
		return math.Log(f(0)), true
	case "atan2":
		return math.Atan2(f(0), f(1)), true
	case "hypot":
		return math.Hypot(f(0), f(1)), true
	case "pow":
		return math.Pow(f(0), f(1)), true
	}
	return nil, false
}
