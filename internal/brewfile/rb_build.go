package brewfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Builtins for running a formula's install, post_install and test code
// (formula_build.rb): the filesystem, processes and superenv's ENV methods.
// They are only reachable through the __mb_* names, which Brewfiles do not
// use.

// resolve makes p absolute against the build's working directory.
func (in *rbInterp) resolve(p string) string {
	if strings.HasPrefix(p, "~") {
		p = in.expandTilde(p)
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(in.workdir(), p)
}

func (in *rbInterp) workdir() string {
	if in.cwd != "" {
		return in.cwd
	}
	wd, _ := os.Getwd()
	return wd
}

func (in *rbInterp) fsErr(line int, err error) {
	if err == nil {
		return
	}
	var pe *fs.PathError
	switch {
	case errors.Is(err, fs.ErrNotExist):
		in.raise("Errno::ENOENT", line, "No such file or directory - %v", errPath(err, pe))
	case errors.Is(err, fs.ErrExist):
		in.raise("Errno::EEXIST", line, "File exists - %v", errPath(err, pe))
	case errors.Is(err, fs.ErrPermission):
		in.raise("Errno::EACCES", line, "Permission denied - %v", errPath(err, pe))
	}
	in.raise("SystemCallError", line, "%v", err)
}

func errPath(err error, pe *fs.PathError) string {
	if errors.As(err, &pe) {
		return pe.Path
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Old + " -> " + le.New
	}
	return err.Error()
}

func copyFile(src, dst string) error {
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		_ = os.Remove(dst)
		return os.Symlink(target, dst)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func copyTree(src, dst string) error {
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return copyFile(src, dst)
	}
	if err := os.MkdirAll(dst, fi.Mode().Perm()|0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyTree(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// moveTree renames src to dst, copying when they are on different devices.
func moveTree(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := copyTree(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

// mbFS is __mb_fs(op, *args).
func (in *rbInterp) mbFS(args []rbValue, line int) rbValue {
	if len(args) == 0 {
		in.raise("ArgumentError", line, "__mb_fs needs an operation")
	}
	op := in.toS(args[0])
	a := func(i int) string { return in.resolve(in.toS(args[i])) }
	switch op {
	case "pwd":
		return in.workdir()
	case "chdir":
		p := a(1)
		if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
			in.raise("Errno::ENOENT", line, "No such file or directory @ dir_chdir - %s", p)
		}
		old := in.cwd
		in.cwd = p
		return old
	case "restore_dir":
		in.cwd = in.toS(args[1])
		return nil
	case "mkpath":
		in.fsErr(line, os.MkdirAll(a(1), 0o755))
		return true
	case "mkdir":
		in.fsErr(line, os.Mkdir(a(1), 0o755))
		return true
	case "write", "append":
		p := a(1)
		flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		if op == "append" {
			flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		}
		f, err := os.OpenFile(p, flags, 0o644)
		in.fsErr(line, err)
		data := in.toS(args[2])
		_, err = f.WriteString(data)
		f.Close()
		in.fsErr(line, err)
		return int64(len(data))
	case "atomic_write":
		// Pathname#atomic_write: a temporary file in the same directory renamed
		// over the path, with the old file's mode (so read-only files work)
		p := a(1)
		mode := os.FileMode(0o666) &^ umask()
		if fi, err := os.Stat(p); err == nil {
			mode = fi.Mode().Perm() | fi.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky)
		}
		f, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".")
		in.fsErr(line, err)
		data := in.toS(args[2])
		_, err = f.WriteString(data)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Chmod(f.Name(), mode)
		}
		if err == nil {
			err = os.Rename(f.Name(), p)
		}
		if err != nil {
			os.Remove(f.Name())
		}
		in.fsErr(line, err)
		return int64(len(data))
	case "read":
		b, err := os.ReadFile(a(1))
		in.fsErr(line, err)
		return string(b)
	case "exist":
		_, err := os.Stat(a(1))
		return err == nil
	case "lexist":
		_, err := os.Lstat(a(1))
		return err == nil
	case "file":
		fi, err := os.Stat(a(1))
		return err == nil && fi.Mode().IsRegular()
	case "dir":
		fi, err := os.Stat(a(1))
		return err == nil && fi.IsDir()
	case "symlink":
		fi, err := os.Lstat(a(1))
		return err == nil && fi.Mode()&os.ModeSymlink != 0
	case "executable":
		fi, err := os.Stat(a(1))
		return err == nil && fi.Mode()&0o111 != 0
	case "size":
		fi, err := os.Stat(a(1))
		in.fsErr(line, err)
		return fi.Size()
	case "readlink":
		t, err := os.Readlink(a(1))
		in.fsErr(line, err)
		return t
	case "realpath":
		p, err := filepath.EvalSymlinks(a(1))
		in.fsErr(line, err)
		return p
	case "children":
		entries, err := os.ReadDir(a(1))
		in.fsErr(line, err)
		out := &rbArray{}
		for _, e := range entries {
			out.v = append(out.v, filepath.Join(a(1), e.Name()))
		}
		return out
	case "glob":
		pat := in.toS(args[1])
		if !filepath.IsAbs(pat) {
			pat = filepath.Join(in.workdir(), pat)
		}
		rel := !filepath.IsAbs(in.toS(args[1])) && !strings.HasPrefix(in.toS(args[1]), "~")
		if strings.HasPrefix(in.toS(args[1]), "~") {
			pat = in.expandTilde(in.toS(args[1]))
		}
		matches := globStar(pat)
		sort.Strings(matches)
		out := &rbArray{}
		for _, m := range matches {
			if rel {
				if r, err := filepath.Rel(in.workdir(), m); err == nil {
					m = r
				}
			}
			out.v = append(out.v, m)
		}
		return out
	case "cp":
		dst := a(2)
		if fi, err := os.Stat(dst); err == nil && fi.IsDir() {
			dst = filepath.Join(dst, filepath.Base(a(1)))
		}
		in.fsErr(line, copyFile(a(1), dst))
		return nil
	case "cp_r":
		dst := a(2)
		if fi, err := os.Stat(dst); err == nil && fi.IsDir() {
			dst = filepath.Join(dst, filepath.Base(a(1)))
		}
		in.fsErr(line, copyTree(a(1), dst))
		return nil
	case "mv":
		dst := a(2)
		if fi, err := os.Stat(dst); err == nil && fi.IsDir() {
			dst = filepath.Join(dst, filepath.Base(a(1)))
		}
		in.fsErr(line, moveTree(a(1), dst))
		return nil
	case "rm":
		in.fsErr(line, os.Remove(a(1)))
		return nil
	case "rm_f":
		_ = os.Remove(a(1))
		return nil
	case "rm_r":
		if _, err := os.Lstat(a(1)); err != nil {
			in.fsErr(line, err)
		}
		in.fsErr(line, removeAllWritable(a(1)))
		return nil
	case "rm_rf":
		in.fsErr(line, removeAllWritable(a(1)))
		return nil
	case "rmdir":
		in.fsErr(line, os.Remove(a(1)))
		return nil
	case "ln_s", "ln_sf":
		target, link := in.toS(args[1]), a(2)
		if fi, err := os.Stat(link); err == nil && fi.IsDir() && op == "ln_s" {
			link = filepath.Join(link, filepath.Base(target))
		}
		if op == "ln_sf" {
			if fi, err := os.Lstat(link); err == nil && fi.Mode()&os.ModeSymlink == 0 && fi.IsDir() {
				link = filepath.Join(link, filepath.Base(target))
			}
			_ = os.Remove(link)
		}
		in.fsErr(line, os.Symlink(target, link))
		return nil
	case "chmod":
		mode, ok := args[1].(int64)
		if !ok {
			n, err := strconv.ParseInt(in.toS(args[1]), 8, 32)
			if err != nil {
				in.raise("ArgumentError", line, "invalid mode %s", rbInspect(args[1]))
			}
			mode = n
		}
		in.fsErr(line, os.Chmod(a(2), os.FileMode(mode)))
		return nil
	case "touch":
		p := a(1)
		if _, err := os.Stat(p); err != nil {
			f, err := os.Create(p)
			in.fsErr(line, err)
			f.Close()
		}
		return nil
	case "mode":
		fi, err := os.Stat(a(1))
		in.fsErr(line, err)
		return int64(fi.Mode().Perm())
	case "now":
		return float64(time.Now().UnixNano()) / 1e9
	case "newest_mtime": // (dir) → the newest regular file's mtime, in seconds
		var newest int64
		_ = filepath.Walk(in.resolve(in.toS(args[1])), func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.Mode().IsRegular() && fi.ModTime().Unix() > newest {
				newest = fi.ModTime().Unix()
			}
			return nil
		})
		return newest
	case "parse_time": // (string, utc?) → epoch seconds, nil if unparseable (Date.parse, Time.parse)
		return parseTime(in.toS(args[1]), len(args) > 2 && truthy(args[2]))
	case "mktime": // (year, month, day, hour, min, sec, utc?) → epoch seconds
		n := func(i int) int {
			if len(args) > i {
				if v, ok := args[i].(int64); ok {
					return int(v)
				}
				if v, ok := args[i].(float64); ok {
					return int(v)
				}
			}
			return map[bool]int{true: 1, false: 0}[i <= 3]
		}
		loc := time.Local
		if len(args) > 7 && truthy(args[7]) {
			loc = time.UTC
		}
		return float64(time.Date(n(1), time.Month(n(2)), n(3), n(4), n(5), n(6), 0, loc).Unix())
	case "strftime": // (format, epoch seconds, utc?)
		var secs float64
		switch n := args[2].(type) {
		case float64:
			secs = n
		case int64:
			secs = float64(n)
		}
		t := time.Unix(0, int64(secs*1e9))
		if truthy(args[3]) {
			t = t.UTC()
		}
		return strftime(in.toS(args[1]), t)
	case "lmode":
		fi, err := os.Lstat(a(1))
		in.fsErr(line, err)
		return int64(fi.Mode().Perm())
	case "mtime":
		fi, err := os.Stat(a(1))
		in.fsErr(line, err)
		return fi.ModTime().Unix()
	case "symlink_at": // File.symlink(target, link): link exactly there
		in.fsErr(line, os.Symlink(in.toS(args[1]), a(2)))
		return int64(0)
	case "rename":
		in.fsErr(line, os.Rename(a(1), a(2)))
		return int64(0)
	case "writable":
		return syscall.Access(a(1), 2) == nil // W_OK
	case "mktmpdir":
		parent := os.TempDir()
		if len(args) > 2 && args[2] != nil {
			parent = a(2)
		}
		in.fsErr(line, os.MkdirAll(parent, 0o755))
		d, err := os.MkdirTemp(parent, in.toS(args[1])+"-")
		in.fsErr(line, err)
		return d
	case "relative": // Pathname#relative_path_from
		r, err := filepath.Rel(a(2), a(1))
		if err != nil {
			in.raise("ArgumentError", line, "different prefix: %q and %q", a(1), a(2))
		}
		return r
	case "binary": // Mach-O or ELF
		f, err := os.Open(a(1))
		if err != nil {
			return false
		}
		defer f.Close()
		var magic [4]byte
		if n, _ := io.ReadFull(f, magic[:]); n < 4 {
			return false
		}
		switch string(magic[:]) {
		case "\x7fELF", "\xcf\xfa\xed\xfe", "\xce\xfa\xed\xfe", "\xca\xfe\xba\xbe":
			return true
		}
		return false
	case "find": // every path below (and including) a(1), depth first
		out := &rbArray{}
		_ = filepath.WalkDir(a(1), func(p string, d fs.DirEntry, err error) error {
			if err == nil {
				out.v = append(out.v, p)
			}
			return nil
		})
		return out
	}
	in.raise("ArgumentError", line, "unknown __mb_fs operation %q", op)
	return nil
}

// mbRun is __mb_run(argv, stdin = nil, mode = nil, env = nil, log = nil):
// runs a command in the build directory with the build environment and
// returns [output, exit status]. mode is nil (output goes to this process's
// stdout and stderr), "capture" (stdout returned), "merge" (stdout and
// stderr returned), "quiet" (both discarded) or "log" (both written to the
// log file, and shown too when the run is verbose). env adds to or (nil
// values) removes from the environment.
func (in *rbInterp) mbRun(args []rbValue, line int) rbValue {
	argv, ok := args[0].(*rbArray)
	if !ok || len(argv.v) == 0 {
		in.raise("ArgumentError", line, "__mb_run needs a command")
	}
	var ss []string
	for _, a := range flatten(argv.v, -1) {
		ss = append(ss, in.toS(a))
	}
	opt := func(i int) rbValue {
		if i < len(args) {
			return args[i]
		}
		return nil
	}
	var cmd *exec.Cmd
	if len(ss) == 1 && strings.ContainsAny(ss[0], " |&;<>()$`\\\"'*?[#~=%\n") {
		cmd = exec.Command("/bin/sh", "-c", ss[0])
	} else {
		cmd = exec.Command(ss[0], ss[1:]...)
	}
	env := in.environ()
	if h, ok := opt(3).(*rbHash); ok {
		set := map[string]*string{}
		for i, k := range h.keys {
			if h.vals[i] == nil {
				set[in.toS(k)] = nil
			} else {
				v := in.toS(h.vals[i])
				set[in.toS(k)] = &v
			}
		}
		var out []string
		for _, kv := range env {
			if _, ok := set[kv[:max(strings.IndexByte(kv, '='), 0)]]; !ok {
				out = append(out, kv)
			}
		}
		for k, v := range set {
			if v != nil {
				out = append(out, k+"="+*v)
			}
		}
		env = out
	}
	cmd.Env = env
	if p := lookPathIn(cmd.Args[0], env); p != "" {
		cmd.Path, cmd.Err = p, nil
	} else if !strings.Contains(cmd.Args[0], "/") {
		in.raise("Errno::ENOENT", line, "No such file or directory - %s", cmd.Args[0])
	}
	cmd.Dir = in.workdir()
	if s := opt(1); s != nil {
		cmd.Stdin = strings.NewReader(in.toS(s))
	}
	var out bytes.Buffer
	mode, _ := opt(2).(string)
	if b, ok := opt(2).(bool); ok && b {
		mode = "capture"
	}
	switch mode {
	case "capture":
		cmd.Stdout, cmd.Stderr = &out, in.stderr
	case "merge":
		cmd.Stdout, cmd.Stderr = &out, &out
	case "quiet":
		cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	case "interactive": // a shell for --interactive: the terminal
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	case "log":
		f, err := os.OpenFile(in.resolve(in.toS(opt(4))), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		in.fsErr(line, err)
		defer f.Close()
		var w io.Writer = f
		if in.run != nil && in.run.Verbose {
			w = io.MultiWriter(f, in.stdout)
		}
		cmd.Stdout, cmd.Stderr = w, w
	default:
		cmd.Stdout, cmd.Stderr = in.stdout, in.stderr
	}
	var err error
	in.blocking(func() { err = cmd.Run() })
	in.setStatus(cmd, err)
	code := int64(0)
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		code = int64(ee.ExitCode())
		if code < 0 {
			code = 128 + 9 // killed by a signal
		}
	default:
		in.raise("Errno::ENOENT", line, "No such file or directory - %s", ss[0])
	}
	return &rbArray{v: []rbValue{out.String(), code}}
}

// mbFetch is __mb_fetch(name, url, using, checksum, specs, mirrors): the
// cached download of a resource (or a checkout, for version control).
func (in *rbInterp) mbFetch(args []rbValue, line int) rbValue {
	if in.run == nil || in.run.Fetch == nil {
		in.raise("RuntimeError", line, "downloads are not available here")
	}
	str := func(i int) string {
		if i < len(args) && args[i] != nil {
			return in.toS(args[i])
		}
		return ""
	}
	req := FetchRequest{Name: str(0), URL: str(1), Using: str(2), SHA256: str(3), Specs: map[string]string{}}
	if h, ok := args[4].(*rbHash); ok {
		for i, k := range h.keys {
			if h.vals[i] != nil {
				req.Specs[in.toS(k)] = in.toS(h.vals[i])
			}
		}
	}
	if len(args) > 5 {
		for _, m := range toArray(args[5]) {
			req.Mirrors = append(req.Mirrors, in.toS(m))
		}
	}
	p, err := in.run.Fetch(req)
	if err != nil {
		in.raise("DownloadError", line, "Failed to download resource %q\n%v", req.Name, err)
	}
	return p
}

// mbExtract is __mb_extract(file, dir, basename): unpacks a download into dir
// the way Homebrew's UnpackStrategy does (a plain file is copied as basename).
func (in *rbInterp) mbExtract(args []rbValue, line int) rbValue {
	if in.run == nil || in.run.Extract == nil {
		in.raise("RuntimeError", line, "unpacking is not available here")
	}
	base := ""
	if len(args) > 2 && args[2] != nil {
		base = in.toS(args[2])
	}
	if err := in.run.Extract(in.resolve(in.toS(args[0])), in.resolve(in.toS(args[1])), base); err != nil {
		in.raise("RuntimeError", line, "%v", err)
	}
	return nil
}

// envExtra is superenv's ENV methods (Library/Homebrew/extend/ENV).
func (in *rbInterp) envExtra(name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	get := func(k string) string { v, _ := in.getenv(k); return v }
	set := func(k, v string) { in.env[k] = &v }
	joinWith := func(k, v, sep string, before bool) {
		cur := get(k)
		switch {
		case cur == "":
			set(k, v)
		case before:
			set(k, v+sep+cur)
		default:
			set(k, cur+sep+v)
		}
	}
	str := func(i int) string {
		if i < len(args) {
			return in.toS(args[i])
		}
		return ""
	}
	keys := func() []string {
		if a, ok := args[0].(*rbArray); ok {
			var ks []string
			for _, k := range a.v {
				ks = append(ks, in.toS(k))
			}
			return ks
		}
		return []string{in.toS(args[0])}
	}
	switch name {
	case "append", "prepend":
		sep := " "
		if len(args) > 2 {
			sep = str(2)
		}
		for _, k := range keys() {
			joinWith(k, str(1), sep, name == "prepend")
		}
		return nil, true
	case "append_path", "prepend_path", "prepend_create_path":
		if name == "prepend_create_path" {
			_ = os.MkdirAll(in.resolve(str(1)), 0o755)
		}
		joinWith(str(0), str(1), ":", name != "append_path")
		return nil, true
	case "append_to_cflags":
		for _, k := range []string{"CFLAGS", "CXXFLAGS", "OBJCFLAGS", "OBJCXXFLAGS"} {
			joinWith(k, str(0), " ", false)
		}
		return nil, true
	case "remove", "remove_from_cflags":
		val := str(1)
		ks := []string{"CFLAGS", "CXXFLAGS", "OBJCFLAGS", "OBJCXXFLAGS"}
		if name == "remove" {
			ks = keys()
		} else {
			val = str(0)
		}
		for _, k := range ks {
			set(k, strings.TrimSpace(strings.ReplaceAll(get(k), val, "")))
		}
		return nil, true
	case "deparallelize":
		// Superenv#deparallelize: MAKEFLAGS goes, HOMEBREW_MAKE_JOBS is 1
		old, oldJobs := get("MAKEFLAGS"), get("HOMEBREW_MAKE_JOBS")
		in.env["MAKEFLAGS"] = nil
		set("HOMEBREW_MAKE_JOBS", "1")
		if blk != nil {
			defer func() {
				set("MAKEFLAGS", old)
				set("HOMEBREW_MAKE_JOBS", oldJobs)
			}()
			return in.callProc(blk, nil, nil), true
		}
		return old, true
	case "make_jobs":
		v := 0
		if m := regexp.MustCompile(`-\w*j(\d+)`).FindStringSubmatch(get("MAKEFLAGS")); m != nil {
			v, _ = strconv.Atoi(m[1])
		}
		return int64(max(v, 1)), true
	case "cc":
		return get("CC"), true
	case "cxx":
		return get("CXX"), true
	case "compiler":
		if hostOS == "darwin" {
			return rbSym("clang"), true
		}
		return rbSym("gcc"), true
	case "cxx11", "libcxx", "libstdcxx", "runtime_cpu_detection", "permit_arch_flags", "refurbish_args",
		"no_weak_imports", "no_fixup_chains", "set_debug_symbols":
		// superenv's HOMEBREW_CCCFG flags, which its cc shim reads
		flag := map[string]string{"runtime_cpu_detection": "d", "permit_arch_flags": "K", "refurbish_args": "O",
			"no_weak_imports": "w", "no_fixup_chains": "f", "set_debug_symbols": "D", "libstdcxx": "h"}[name]
		cc := get("HOMEBREW_CC")
		switch name {
		case "cxx11":
			flag = "x"
			if cc == "clang" {
				flag += "g"
			}
		case "libcxx":
			if strings.Contains(cc, "clang") {
				flag = "g"
			}
		}
		if get("HOMEBREW_ENV") == "super" {
			set("HOMEBREW_CCCFG", get("HOMEBREW_CCCFG")+flag)
		}
		return nil, true
	case "O0", "O1", "O3", "Os":
		if blk != nil {
			old := get("HOMEBREW_OPTIMIZATION_LEVEL")
			set("HOMEBREW_OPTIMIZATION_LEVEL", name)
			defer set("HOMEBREW_OPTIMIZATION_LEVEL", old)
			return in.callProc(blk, nil, nil), true
		}
		set("HOMEBREW_OPTIMIZATION_LEVEL", name)
		return nil, true
	case "permit_weak_imports", "set_cpu_flags", "no_optimization", "generic_flags", "keg_only_deps",
		"universal_binary", "m64", "m32", "x11", "minimal_optimization", "clear_sensitive_environment!",
		"activate_extensions!", "setup_build_environment":
		return nil, true
	case "with_build_environment":
		if blk != nil {
			return in.callProc(blk, nil, nil), true
		}
		return nil, true
	case "update", "merge!":
		if h, ok := args[0].(*rbHash); ok {
			for i, k := range h.keys {
				set(in.toS(k), in.toS(h.vals[i]))
			}
		}
		return nil, true
	}
	return nil, false
}

// strftime is Ruby's Time#strftime for the common directives.
func strftime(f string, t time.Time) string {
	var b strings.Builder
	for i := 0; i < len(f); i++ {
		if f[i] != '%' || i+1 == len(f) {
			b.WriteByte(f[i])
			continue
		}
		i++
		colon := false
		if f[i] == ':' && i+1 < len(f) {
			colon = true
			i++
		}
		switch f[i] {
		case 'Y':
			b.WriteString(strconv.Itoa(t.Year()))
		case 'y':
			b.WriteString(t.Format("06"))
		case 'm':
			b.WriteString(t.Format("01"))
		case 'd':
			b.WriteString(t.Format("02"))
		case 'e':
			b.WriteString(t.Format("_2"))
		case 'H':
			b.WriteString(t.Format("15"))
		case 'I':
			b.WriteString(t.Format("03"))
		case 'M':
			b.WriteString(t.Format("04"))
		case 'S':
			b.WriteString(t.Format("05"))
		case 'L':
			b.WriteString(t.Format(".000")[1:])
		case 'p':
			b.WriteString(t.Format("PM"))
		case 'z':
			if colon {
				b.WriteString(t.Format("-07:00"))
			} else {
				b.WriteString(t.Format("-0700"))
			}
		case 'Z':
			b.WriteString(t.Format("MST"))
		case 'b', 'h':
			b.WriteString(t.Format("Jan"))
		case 'B':
			b.WriteString(t.Format("January"))
		case 'a':
			b.WriteString(t.Format("Mon"))
		case 'A':
			b.WriteString(t.Format("Monday"))
		case 'j':
			b.WriteString(fmt.Sprintf("%03d", t.YearDay()))
		case 's':
			b.WriteString(strconv.FormatInt(t.Unix(), 10))
		case 'F':
			b.WriteString(t.Format("2006-01-02"))
		case 'T':
			b.WriteString(t.Format("15:04:05"))
		case 'u':
			wd := int(t.Weekday())
			if wd == 0 {
				wd = 7
			}
			b.WriteString(strconv.Itoa(wd))
		case 'w':
			b.WriteString(strconv.Itoa(int(t.Weekday())))
		case '%':
			b.WriteByte('%')
		default:
			b.WriteByte('%')
			b.WriteByte(f[i])
		}
	}
	return b.String()
}

// lookPathIn is exec.LookPath against the PATH in env (the build's, not
// this process's).
func lookPathIn(name string, env []string) string {
	if strings.Contains(name, "/") {
		return name
	}
	path := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			path = v
		}
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// removeAllWritable is os.RemoveAll that first makes read-only directories
// writable (Homebrew's chmod_rm_rf; Go's module cache is read-only).
func removeAllWritable(p string) error {
	err := os.RemoveAll(p)
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	_ = filepath.WalkDir(p, func(q string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			if fi, e := d.Info(); e == nil {
				_ = os.Chmod(q, fi.Mode().Perm()|0o700)
			}
		}
		return nil
	})
	return os.RemoveAll(p)
}

// parseTime reads the date and time formats formula code hands Date.parse,
// DateTime.parse and Time.parse.
func parseTime(s string, utc bool) rbValue {
	s = strings.TrimSpace(s)
	loc := time.Local
	if utc {
		loc = time.UTC
	}
	layouts := []string{
		time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05 -0700", "2006-01-02 15:04:05 MST",
		"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02", "20060102T150405Z", "20060102",
		time.RFC1123Z, time.RFC1123, time.RFC850, time.ANSIC, time.UnixDate, time.RubyDate,
		"Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST", "2 Jan 2006 15:04:05 -0700",
		"2 January 2006", "2 Jan 2006", "January 2, 2006", "Jan 2, 2006", "January 2 2006", "Jan 2 2006",
		"Mon Jan 2 2006", "Mon, Jan 2 2006", "2006/01/02", "01/02/2006", "2006.01.02", "Jan 2006", "January 2006",
		"02-Jan-2006", "2-Jan-2006", "2006-Jan-02",
	}
	for _, l := range layouts {
		if t, err := time.ParseInLocation(l, s, loc); err == nil {
			return float64(t.UnixNano()) / 1e9
		}
	}
	// a date somewhere in a longer string, as Date.parse finds it
	for _, re := range []string{`\d{4}-\d{2}-\d{2}`, `\d{1,2} [A-Z][a-z]+ \d{4}`, `[A-Z][a-z]+ \d{1,2},? \d{4}`} {
		if m := regexp.MustCompile(re).FindString(s); m != "" && m != s {
			return parseTime(m, utc)
		}
	}
	return nil
}

// umask is the process's file mode creation mask.
func umask() os.FileMode {
	m := syscall.Umask(0)
	syscall.Umask(m)
	return os.FileMode(m)
}
