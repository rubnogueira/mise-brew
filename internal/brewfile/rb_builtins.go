package brewfile

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/version"
)

// dslKinds are the Brewfile entry methods (Homebrew's Bundle::Dsl).
var dslKinds = map[string]bool{
	"tap": true, "brew": true, "cask": true, "mas": true, "vscode": true, "cursor": true,
	"antigravity": true, "whalebrew": true, "go": true, "cargo": true, "npm": true,
	"uv": true, "flatpak": true, "winget": true, "krew": true,
}

var kernelMethods = map[string]bool{
	"puts": true, "print": true, "p": true, "pp": true, "warn": true, "require": true,
	"require_relative": true, "load": true, "raise": true, "fail": true, "instance_eval": true,
	"eval": true, "system": true, "format": true, "sprintf": true, "lambda": true, "proc": true,
	"block_given?": true, "loop": true, "Integer": true, "Float": true, "String": true,
	"Array": true, "Hash": true, "abort": true, "exit": true, "exit!": true, "__dir__": true,
	"__method__": true, "respond_to?": true, "send": true, "public_send": true, "__send__": true,
	"binding": true, "catch": true, "at_exit": true, "sleep": true, "caller": true,
	"freeze": true, "frozen?": true, "nil?": true, "is_a?": true, "kind_of?": true,
	"instance_variable_get": true, "instance_variable_set": true, "instance_variable_defined?": true,
	"method_missing": true, "tap": true, "then": true, "yield_self": true, "itself": true,
	"cask_args": true,
}

// hostOS and hostArch are the platform Brewfile conditions are evaluated for
// (variables so tests can pin them).
var hostOS, hostArch = runtime.GOOS, runtime.GOARCH

var (
	macosVersionOnce sync.Once
	macosVersionStr  string
	// macosVersionFn returns the macOS product version ("15.1"), "" off macOS.
	macosVersionFn = func() string {
		macosVersionOnce.Do(func() {
			if v := os.Getenv("MISEBREW_MACOS_VERSION"); v != "" {
				macosVersionStr = v
				return
			}
			if runtime.GOOS != "darwin" {
				return
			}
			if out, err := exec.Command("sw_vers", "-productVersion").Output(); err == nil {
				macosVersionStr = strings.TrimSpace(string(out))
			}
		})
		return macosVersionStr
	}
)

func hostMacOSVersion() string {
	if hostOS != "darwin" {
		return ""
	}
	return macosVersionFn()
}

// --- self (main / the Bundle DSL) ---------------------------------------------

func (in *rbInterp) callSelf(name string, args []rbValue, blk *rbProc, line int, sc *scope) rbValue {
	if self := selfOf(sc); self != rbMain {
		// inside a Brewfile-defined class: its methods, then Kernel's; the
		// Brewfile DSL and the Brewfile's own defs belong to Bundle::Dsl
		if c, ok := self.(*rbUserClass); ok && sc.frame != nil && sc.frame.sclass {
			// class << self: attr_* and define_method make class methods
			switch name {
			case "attr_reader", "attr_writer", "attr_accessor":
				for _, n := range symArgs(in, args) {
					if name != "attr_writer" {
						c.sreaders[n] = true
					}
					if name != "attr_reader" {
						c.swriters[n] = true
					}
				}
				return nil
			case "define_method":
				v := in.callClass(c, name, args, blk, line)
				if m := c.imethods[in.toS(args[0])]; m != nil {
					delete(c.imethods, in.toS(args[0]))
					m.single = true
					c.smethods[m.name] = m
				}
				return v
			}
		}
		// the object's own methods win over Kernel's, as in Ruby
		if in.userResponds(self, name) || !kernelOnly[name] || (in.run != nil && in.methods[name] != nil) {
			// (formula code runs with Ruby's rule: before method_missing)
			if !in.userResponds(self, name) && (in.run != nil || !in.userResponds(self, "method_missing")) {
				if d := in.methods[name]; d != nil {
					// a top-level def: a private method of every object
					return in.callDef(d, args, blk, line)
				}
			}
			return in.callSelfUser(self, name, args, blk, line)
		}
		return in.callSelfKernel(name, args, blk, line, sc)
	}
	if d := in.methods[name]; d != nil {
		return in.callDef(d, args, blk, line)
	}
	if dslKinds[name] {
		in.dslEntry(name, args, blk, line)
		return nil
	}
	if name == "cask_args" {
		in.caskArgsCall(args, line)
		return nil
	}
	return in.callSelfKernel(name, args, blk, line, sc)
}

// kernelOnly are Kernel methods a method of a Brewfile-defined class can
// call on itself (they are private methods of every object).
var kernelOnly = map[string]bool{
	"puts": true, "print": true, "p": true, "pp": true, "warn": true, "require": true,
	"require_relative": true, "load": true, "raise": true, "fail": true, "format": true,
	"sprintf": true, "printf": true, "lambda": true, "proc": true, "loop": true, "Integer": true,
	"Float": true, "String": true, "Array": true, "Hash": true, "abort": true, "exit": true,
	"exit!": true, "sleep": true, "system": true, "catch": true, "throw": true, "at_exit": true,
	"binding": true, "block_given?": true, "__dir__": true, "__method__": true, "caller": true,
	"rand": true, "srand": true, "`": true, "gets": true, "which": true, "with_env": true,
	"__misebrew_version_compare": true, "__misebrew_version_detect": true, "__misebrew_version_tokens": true,
	"__misebrew_formula_version": true, "__misebrew_extname": true, "__misebrew_ignoring_gaps": true,
	"Pathname": true, "__mb_fs": true, "__mb_run": true, "__mb_fetch": true, "__mb_extract": true,
	"__mb_spawn": true, "__mb_proc": true, "__mb_io": true, "__mb_net": true, "__mb_deadline": true,
	"__mb_digest": true, "__mb_random": true, "__mb_thread": true, "__mb_yaml": true, "__mb_xml": true,
	"__mb_x509": true, "__mb_url": true, "__mb_macho": true, "__mb_formula": true, "__mb_sys": true, "__mb_livecheck": true,
}

// userResponds: self's class (or its singleton) defines name.
func (in *rbInterp) userResponds(self rbValue, name string) bool {
	switch s := self.(type) {
	case *rbUserClass:
		return s.findSMethod(name) != nil
	case *rbInstance:
		return s.cls.findIMethod(name) != nil
	}
	return false
}

func (in *rbInterp) callSelfUser(self rbValue, name string, args []rbValue, blk *rbProc, line int) rbValue {
	switch s := self.(type) {
	case *rbUserClass:
		return in.callClass(s, name, args, blk, line)
	case *rbInstance:
		return in.callInstance(s, name, args, blk, line)
	}
	return in.gap(line, "a method call on "+rbInspect(self))
}

// callSelfKernel runs a Kernel method (puts, raise, require, ...).
func (in *rbInterp) callSelfKernel(name string, args []rbValue, blk *rbProc, line int, sc *scope) rbValue {
	switch name {
	case "puts":
		in.puts(in.stdout, args)
		return nil
	case "print":
		for _, a := range args {
			fmt.Fprint(in.stdout, in.toS(a))
		}
		return nil
	case "p", "pp":
		for _, a := range args {
			fmt.Fprintln(in.stdout, rbInspect(a))
		}
		switch len(args) {
		case 0:
			return nil
		case 1:
			return args[0]
		}
		return &rbArray{v: args}
	case "warn":
		var ss []rbValue
		for _, a := range args {
			if _, ok := a.(*rbHash); !ok {
				ss = append(ss, a)
			}
		}
		in.puts(in.stderr, ss)
		return nil
	case "require":
		if len(args) == 1 {
			lib := in.toS(args[0])
			if filepath.IsAbs(lib) || strings.HasPrefix(lib, "./") || strings.HasPrefix(lib, "../") {
				// require "/path/to/file": load it once
				p := lib
				if filepath.Ext(p) == "" {
					p += ".rb"
				}
				if !filepath.IsAbs(p) {
					p = filepath.Join(in.dir(), p)
				}
				if in.loaded[p] {
					return false
				}
				in.loaded[p] = true
				in.ensureTapFile(p)
				data, err := os.ReadFile(p)
				if err != nil {
					in.raise("LoadError", line, "cannot load such file -- %s", lib)
				}
				in.evalSource(string(data), p, newScope(nil, &frame{name: "<top (required)>"}))
				return true
			}
			if knownLibs[lib] || in.formulaVersion != nil {
				// in a formula, Homebrew's own libraries are already loaded
				return true
			}
			return in.gap(line, fmt.Sprintf("require %q", lib))
		}
		return nil
	case "require_relative", "load":
		if len(args) == 0 {
			in.raise("ArgumentError", line, "wrong number of arguments")
		}
		p := in.toS(args[0])
		if name == "require_relative" {
			if filepath.Ext(p) == "" {
				p += ".rb"
			}
			p = filepath.Join(in.dir(), p)
		} else if !filepath.IsAbs(p) {
			p = filepath.Join(in.dir(), p)
		}
		if name == "require_relative" && in.loaded[p] {
			return false
		}
		in.loaded[p] = true
		in.ensureTapFile(p)
		data, err := os.ReadFile(p)
		if err != nil {
			in.raise("LoadError", line, "cannot load such file -- %s", p)
		}
		in.evalSource(string(data), p, newScope(nil, &frame{name: "<top (required)>"}))
		return true
	case "raise", "fail":
		in.raiseValue(args, line)
	case "abort":
		if len(args) > 0 {
			fmt.Fprintln(in.stderr, in.toS(args[0]))
		}
		panic(&rbError{class: "SystemExit", msg: "exit", line: line, status: 1})
	case "exit", "exit!":
		status := 0
		if len(args) > 0 {
			switch v := args[0].(type) {
			case bool:
				if !v {
					status = 1
				}
			case int64:
				status = int(v)
			}
		}
		panic(&rbError{class: "SystemExit", msg: "exit", line: line, status: status})
	case "instance_eval", "eval", "class_eval", "module_eval", "instance_exec":
		if blk != nil && len(args) == 0 {
			return in.callProc(blk, nil, nil)
		}
		if len(args) == 0 {
			in.raise("ArgumentError", line, "wrong number of arguments (given 0, expected 1..3)")
		}
		file := in.file
		if len(args) > 1 {
			file = in.toS(args[1])
		}
		evalScope := newScope(nil, sc.frame)
		if name == "eval" {
			evalScope = sc
		}
		return in.evalSource(in.toS(args[0]), file, evalScope)
	case "system":
		return in.system(args, line)
	case "format", "sprintf":
		if len(args) == 0 {
			in.raise("ArgumentError", line, "too few arguments")
		}
		return in.format(in.toS(args[0]), args[1:], line)
	case "lambda", "proc":
		if blk == nil {
			in.raise("ArgumentError", line, "tried to create Proc object without a block")
		}
		return &rbProc{blk: blk.blk, sc: blk.sc, native: blk.native, lambda: name == "lambda"}
	case "block_given?":
		return sc.frame != nil && sc.frame.block != nil
	case "loop":
		if blk == nil {
			return in.gap(line, "loop without a block")
		}
		for {
			in.tick(line)
			in.callProc(blk, nil, nil)
		}
	case "Integer":
		if len(args) == 0 {
			in.raise("ArgumentError", line, "wrong number of arguments")
		}
		switch x := args[0].(type) {
		case int64:
			return x
		case float64:
			return int64(x)
		case string:
			n, err := strconv.ParseInt(strings.ReplaceAll(strings.TrimSpace(x), "_", ""), 0, 64)
			if err != nil {
				in.raise("ArgumentError", line, "invalid value for Integer(): %s", rbInspect(x))
			}
			return n
		}
		in.raise("TypeError", line, "can't convert %s into Integer", className(args[0]))
	case "Float":
		if len(args) == 0 {
			in.raise("ArgumentError", line, "wrong number of arguments")
		}
		switch x := args[0].(type) {
		case int64:
			return float64(x)
		case float64:
			return x
		case string:
			f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
			if err != nil {
				in.raise("ArgumentError", line, "invalid value for Float(): %s", rbInspect(x))
			}
			return f
		}
		in.raise("TypeError", line, "can't convert %s into Float", className(args[0]))
	case "String":
		if len(args) == 0 {
			in.raise("ArgumentError", line, "wrong number of arguments")
		}
		return in.toS(args[0])
	case "Array":
		if len(args) == 0 {
			in.raise("ArgumentError", line, "wrong number of arguments")
		}
		if args[0] == nil {
			return &rbArray{}
		}
		return &rbArray{v: toArray(args[0])}
	case "Hash":
		if len(args) > 0 {
			if h, ok := args[0].(*rbHash); ok {
				return h
			}
		}
		return newHash()
	case "__dir__":
		return in.dir()
	case "__method__":
		if sc.frame != nil && sc.frame.name != "" && !strings.HasPrefix(sc.frame.name, "<") {
			return rbSym(sc.frame.name)
		}
		return nil
	case "respond_to?":
		if len(args) == 0 {
			return false
		}
		n := in.toS(args[0])
		return in.methods[n] != nil || dslKinds[n] || kernelMethods[n]
	case "send", "public_send", "__send__":
		if len(args) == 0 {
			in.raise("ArgumentError", line, "no method name given")
		}
		return in.callSelf(in.toS(args[0]), args[1:], blk, line, sc)
	case "sleep":
		if in.run != nil { // formula code really waits
			return in.mbThread(append([]rbValue{"sleep"}, args...), nil, line)
		}
		return int64(0)
	case "catch", "throw", "caller", "at_exit":
		if in.run != nil { // formula code: Kernel's own
			return in.kernelControl(name, args, blk, line)
		}
		return in.gap(line, "`"+name+"`")
	case "binding", "method_missing", "instance_variable_set":
		return in.gap(line, "`"+name+"`")
	case "define_method", "private", "public", "protected", "module_function", "attr_reader", "attr_accessor", "include":
		// Module methods: Bundle::Dsl, which runs the Brewfile, has none
		in.raise("NoMethodError", line, "undefined method '%s' for an instance of Homebrew::Bundle::Dsl", name)
	case "__misebrew_version_compare":
		return int64(version.Compare(in.toS(args[0]), in.toS(args[1])))
	case "__misebrew_version_detect":
		tag := ""
		if len(args) > 1 && args[1] != nil {
			tag = in.toS(args[1])
		}
		return version.Detect(in.toS(args[0]), tag)
	case "Pathname":
		// Kernel#Pathname
		if d := in.methods["Pathname"]; d != nil {
			return in.callDef(d, args, blk, line)
		}
		return in.toS(args[0])
	case "__mb_fs":
		return in.mbFS(args, line)
	case "__mb_run":
		return in.mbRun(args, line)
	case "__mb_fetch":
		return in.mbFetch(args, line)
	case "__mb_spawn":
		return in.mbSpawn(args, line)
	case "__mb_proc":
		return in.mbProcOp(args, line)
	case "__mb_io":
		return in.mbIOOp(args, line)
	case "__mb_net":
		return in.mbNet(args, line)
	case "__mb_deadline":
		return in.mbDeadline(args)
	case "__mb_digest":
		return in.mbDigest(args, line)
	case "__mb_random":
		return in.mbRandom(args)
	case "__mb_thread":
		return in.mbThread(args, blk, line)
	case "__mb_yaml":
		return in.mbYAML(args, line)
	case "__mb_xml":
		return in.mbXML(args, line)
	case "__mb_x509":
		return in.mbX509(args, line)
	case "__mb_url":
		return in.mbURL(args, line)
	case "__mb_macho":
		return in.mbMachO(args, line)
	case "__mb_formula":
		return in.mbFormula(args, line)
	case "__mb_sys":
		return in.mbSys(args, line)
	case "__mb_livecheck":
		return in.mbLivecheck(args, line)
	case "__mb_extract":
		return in.mbExtract(args, line)
	case "__misebrew_extname":
		return version.Extname(in.toS(args[0]))
	case "__misebrew_ignoring_gaps":
		saved := in.incomplete
		defer func() { in.incomplete = saved }()
		if blk == nil {
			return nil
		}
		return in.callProc(blk, nil, nil)
	case "__misebrew_formula_version":
		if in.formulaVersion != nil {
			return in.formulaVersion(in.toS(args[0]))
		}
		return ""
	case "__misebrew_version_tokens":
		out := &rbArray{}
		for _, t := range version.Tokens(in.toS(args[0])) {
			out.v = append(out.v, t)
		}
		return out
	case "method", "public_method":
		// method(:brew): a callable for one of the Brewfile's methods
		if len(args) != 1 {
			in.raise("ArgumentError", line, "wrong number of arguments (given %d, expected 1)", len(args))
		}
		m := in.toS(args[0])
		return &rbProc{lambda: true, native: func(a []rbValue, b *rbProc) rbValue { return in.callSelf(m, a, b, line, sc) }}
	case "instance_variable_get":
		if len(args) == 1 {
			return in.ivars[in.toS(args[0])]
		}
		return nil
	case "instance_variable_defined?":
		if len(args) == 1 {
			_, ok := in.ivars[in.toS(args[0])]
			return ok
		}
		return false
	}
	if kernelMethods[name] || objectMethods[name] {
		return in.call(rbMain, name, args, blk, line)
	}
	if rubyObjectMethods[name] || dslInstanceMethods[name] {
		// a method a Ruby Bundle::Dsl has that the evaluator lacks
		return in.gap(line, fmt.Sprintf("the method `%s`", name))
	}
	// As in Homebrew: a method Bundle::Dsl does not have stops the Brewfile.
	if len(args) == 0 && blk == nil {
		in.raise("NameError", line, "undefined local variable or method '%s' for an instance of Homebrew::Bundle::Dsl", name)
	}
	in.raise("NoMethodError", line, "undefined method '%s' for an instance of Homebrew::Bundle::Dsl", name)
	return nil
}

// rubyObjectMethods are the methods (public and private) of a Ruby 3.4
// Object, plus Homebrew's Kernel extensions; calling one the evaluator does
// not implement is a gap, not an error.
var rubyObjectMethods = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range strings.Fields(`! != !~ <=> == === Array Complex Float Hash Integer Pathname
		Rational String __callee__ __dir__ __id__ __method__ __send__ ` + "`" + ` abort at_exit autoload
		autoload? binding block_given? caller caller_locations catch class clone
		define_singleton_method display dup enum_for eql? equal? eval exec exit exit! extend fail
		fork format freeze frozen? gem gets global_variables hash initialize instance_eval
		instance_exec instance_of? instance_variable_defined? instance_variable_get
		instance_variable_set instance_variables is_a? iterator? itself kind_of? lambda load
		local_variables loop method method_missing methods nil? object_id open p pp print printf
		private_methods proc protected_methods public_method public_methods public_send putc puts
		raise rand readline readlines remove_instance_variable require require_relative
		respond_to? respond_to_missing? select send set_trace_func singleton_class
		singleton_method singleton_methods sleep spawn sprintf srand syscall system tap test then
		throw to_enum to_s trace_var trap untrace_var warn yield_self
		which with_env blank? present? presence`) {
		m[n] = true
	}
	return m
}()

// dslInstanceMethods are Bundle::Dsl's own methods besides the entry methods.
var dslInstanceMethods = map[string]bool{
	"entries": true, "cask_arguments": true, "input": true, "process": true, "validate_type!": true,
}

var knownLibs = map[string]bool{
	"json": true, "set": true, "socket": true, "etc": true, "English": true, "rbconfig": true,
	"pathname": true, "fileutils": true, "shellwords": true, "open3": true, "time": true,
	"date": true, "uri": true, "tmpdir": true, "tempfile": true, "yaml": true, "erb": true,
	"digest": true, "securerandom": true, "optparse": true, "ostruct": true, "forwardable": true,
	"io/console": true, "stringio": true, "timeout": true, "net/http": true, "open-uri": true,
	"resolv": true, "base64": true, "logger": true, "pp": true,
}

func (in *rbInterp) dir() string {
	if in.file == "" || in.file == "-" {
		wd, _ := os.Getwd()
		return wd
	}
	abs, err := filepath.Abs(in.file)
	if err != nil {
		return filepath.Dir(in.file)
	}
	return filepath.Dir(abs)
}

func (in *rbInterp) puts(w interface{ Write([]byte) (int, error) }, args []rbValue) {
	if len(args) == 0 {
		fmt.Fprintln(w)
		return
	}
	var emit func(v rbValue)
	emit = func(v rbValue) {
		if a, ok := v.(*rbArray); ok {
			if len(a.v) == 0 {
				fmt.Fprintln(w)
			}
			for _, e := range a.v {
				emit(e)
			}
			return
		}
		s := in.toS(v)
		if strings.HasSuffix(s, "\n") {
			fmt.Fprint(w, s)
		} else {
			fmt.Fprintln(w, s)
		}
	}
	for _, a := range args {
		emit(a)
	}
}

func (in *rbInterp) raiseValue(args []rbValue, line int) {
	if len(args) == 0 {
		if e, ok := in.gvars["$!"].(*rbError); ok {
			panic(e)
		}
		in.raise("RuntimeError", line, "unhandled exception")
	}
	switch x := args[0].(type) {
	case *rbError:
		panic(x)
	case *rbUserClass:
		if x.errorBase() == "" {
			in.raise("TypeError", line, "exception class/object expected")
		}
		msg := x.name
		if len(args) > 1 {
			msg = in.toS(args[1])
		}
		panic(&rbError{class: x.name, msg: msg, line: line})
	case *rbClass:
		msg := x.name
		if len(args) > 1 {
			msg = in.toS(args[1])
		}
		panic(&rbError{class: x.name, msg: msg, line: line})
	}
	panic(&rbError{class: "RuntimeError", msg: in.toS(args[0]), line: line})
}

// --- constants ----------------------------------------------------------------

var classNames = map[string]bool{
	"Object": true, "BasicObject": true, "String": true, "Symbol": true, "Integer": true, "Float": true,
	"Numeric": true, "Array": true, "Hash": true, "NilClass": true, "TrueClass": true,
	"FalseClass": true, "Range": true, "Proc": true, "Regexp": true, "Comparable": true,
	"Enumerable": true, "Kernel": true, "MatchData": true, "Exception": true, "Class": true,
	"Module": true,
}

func (in *rbInterp) constant(x *nConst, sc *scope) rbValue {
	if x.scope == nil {
		if v, ok := in.lexicalConst(x.name, sc); ok {
			return v
		}
		if v, ok := in.consts[x.name]; ok {
			return v
		}
		return in.builtinConst(x.name, x.line)
	}
	if _, top := x.scope.(*nTop); top {
		if v, ok := in.consts[x.name]; ok {
			return v
		}
		return in.builtinConst(x.name, x.line)
	}
	outer := in.eval(x.scope, sc)
	switch o := outer.(type) {
	case *rbUnknown:
		return o
	case *rbUserClass:
		if v, ok := o.lookupConst(x.name); ok {
			return v
		}
		in.raise("NameError", x.line, "uninitialized constant %s::%s", o.name, x.name)
	case *rbClass:
		full := o.name + "::" + x.name
		// formula_build.rb defines some of what lives under builtin
		// modules (MacOS::CLT is MisebrewMacOSCLT)
		if v, ok := in.consts["Misebrew"+strings.ReplaceAll(full, "::", "")]; ok && in.run != nil {
			return v
		}
		switch full {
		case "Errno::EADDRINUSE", "Errno::EHOSTUNREACH", "Errno::ETIMEDOUT", "Errno::EAGAIN":
			return &rbClass{full}
		case "File::RDONLY":
			return int64(os.O_RDONLY)
		case "File::WRONLY":
			return int64(os.O_WRONLY)
		case "File::RDWR":
			return int64(os.O_RDWR)
		case "File::CREAT":
			return int64(os.O_CREATE)
		case "File::TRUNC":
			return int64(os.O_TRUNC)
		case "File::APPEND":
			return int64(os.O_APPEND)
		case "File::EXCL":
			return int64(os.O_EXCL)
		case "Regexp::IGNORECASE":
			return int64(1)
		case "Regexp::EXTENDED":
			return int64(2)
		case "Regexp::MULTILINE":
			return int64(4)
		case "Math::PI":
			return math.Pi
		case "Math::E":
			return math.E
		case "Hardware::CPU", "OS::Mac", "OS::Linux", "Process::Status", "Gem::Version",
			"JSON::ParserError", "JSON::GeneratorError", "JSON::JSONError",
			"Errno::ENOENT", "Errno::EACCES", "Errno::EEXIST", "Errno::ENOTDIR", "Errno::EISDIR",
			"Errno::ESRCH", "Errno::EPERM", "Errno::ECHILD", "Errno::ECONNREFUSED", "Errno::EPIPE", "Errno::EIO",
			"Errno::ECONNRESET":
			return &rbClass{full}
		case "RbConfig::CONFIG":
			return rbConfig()
		case "File::NULL":
			return "/dev/null"
		case "Process::WNOHANG", "Process::CLOCK_MONOTONIC":
			return int64(1)
		case "Process::CLOCK_REALTIME", "Process::WUNTRACED":
			return int64(0)
		case "File::SEPARATOR":
			return "/"
		case "File::PATH_SEPARATOR":
			return ":"
		case "Object::ENV":
			return &rbClass{"ENV"}
		}
		if o.name == "Object" {
			return in.builtinConst(x.name, x.line)
		}
	}
	return in.gap(x.line, rbInspect(outer)+"::"+x.name)
}

func (in *rbInterp) builtinConst(name string, line int) rbValue {
	switch name {
	case "RUBY_PLATFORM":
		return rubyPlatform()
	case "RUBY_VERSION":
		return "3.4.7"
	case "RUBY_ENGINE":
		return "ruby"
	case "RUBY_PATCHLEVEL":
		return int64(0)
	case "ARGV":
		return &rbArray{}
	case "STDOUT", "STDERR":
		return &rbClass{name}
	case "OS", "Hardware", "MacOS", "ENV", "File", "Dir", "Socket", "Etc", "RbConfig", "Process",
		"Gem", "Errno", "Kernel", "Math", "IO", "Pathname", "Shellwords", "Struct", "Data", "JSON":
		return &rbClass{name}
	}
	if classNames[name] || errorIsA(name, "Exception") {
		return &rbClass{name}
	}
	// Ruby and Homebrew define many more constants than this evaluator
	// models; one it doesn't know is a gap, not a NameError
	return in.gap(line, "the constant "+name)
}

func rubyPlatform() string {
	arch := "x86_64"
	if hostArch == "arm64" {
		arch = "arm64"
	}
	switch hostOS {
	case "darwin":
		major := strings.SplitN(hostMacOSVersion(), ".", 2)[0]
		kernel := map[string]string{"26": "25", "15": "24", "14": "23", "13": "22", "12": "21", "11": "20"}[major]
		if kernel == "" {
			kernel = "24"
		}
		return arch + "-darwin" + kernel
	case "linux":
		if arch == "arm64" {
			arch = "aarch64"
		}
		return arch + "-linux"
	}
	return arch + "-" + hostOS
}

func rbConfig() *rbHash {
	h := newHash()
	hostOSName := "linux-gnu"
	if hostOS == "darwin" {
		hostOSName = strings.SplitN(rubyPlatform(), "-", 2)[1]
	}
	cpu := "x86_64"
	if hostArch == "arm64" {
		cpu = "arm64"
		if hostOS == "linux" {
			cpu = "aarch64"
		}
	}
	h.set("host_os", hostOSName)
	h.set("host_cpu", cpu)
	h.set("arch", rubyPlatform())
	h.set("ruby_version", "3.4.0")
	return h
}

// --- type helpers -------------------------------------------------------------

func className(v rbValue) string {
	switch x := v.(type) {
	case *rbEnum:
		return "Enumerator"
	case *rbInstance:
		return x.cls.name
	case *rbUserClass:
		if x.module {
			return "Module"
		}
		return "Class"
	case nil:
		return "NilClass"
	case bool:
		if x {
			return "TrueClass"
		}
		return "FalseClass"
	case int64:
		return "Integer"
	case float64:
		return "Float"
	case string:
		return "String"
	case rbSym:
		return "Symbol"
	case *rbArray:
		return "Array"
	case *rbHash:
		return "Hash"
	case *rbRange:
		return "Range"
	case *rbProc:
		return "Proc"
	case *rbClass:
		return "Module"
	case *rbError:
		return x.class
	case *rbRegexpV:
		return "Regexp"
	case *rbMatch:
		return "MatchData"
	case *rbVersion:
		return "MacOSVersion"
	case *rbStatus:
		return "Process::Status"
	}
	return "Object"
}

func (in *rbInterp) isA(v rbValue, class string) rbValue {
	if u, ok := v.(*rbUnknown); ok {
		return u
	}
	c := className(v)
	switch class {
	case c, "Object", "BasicObject", "Kernel":
		return true
	case "Numeric", "Comparable":
		return c == "Integer" || c == "Float" || (class == "Comparable" && (c == "String" || c == "MacOSVersion"))
	case "Enumerable":
		return c == "Array" || c == "Hash" || c == "Range"
	case "Gem::Version":
		return c == "MacOSVersion"
	}
	if e, ok := v.(*rbError); ok {
		return in.errorIsA(e.class, class)
	}
	return false
}

func rbEq(a, b rbValue) bool {
	switch x := a.(type) {
	case *rbInstance:
		y, ok := b.(*rbInstance)
		if !ok || x.cls != y.cls || !x.cls.isStruct() {
			return ok && x == y
		}
		for _, f := range x.cls.structFields() {
			if !rbEq(x.ivars["@"+f], y.ivars["@"+f]) {
				return false
			}
		}
		return true
	case *rbUserClass:
		return a == b
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case int64:
		switch y := b.(type) {
		case int64:
			return x == y
		case float64:
			return float64(x) == y
		}
		return false
	case float64:
		switch y := b.(type) {
		case int64:
			return x == float64(y)
		case float64:
			return x == y
		}
		return false
	case string:
		y, ok := b.(string)
		return ok && x == y
	case rbSym:
		y, ok := b.(rbSym)
		return ok && x == y
	case *rbArray:
		y, ok := b.(*rbArray)
		if !ok || len(x.v) != len(y.v) {
			return false
		}
		for i := range x.v {
			if !rbEq(x.v[i], y.v[i]) {
				return false
			}
		}
		return true
	case *rbHash:
		y, ok := b.(*rbHash)
		if !ok || len(x.keys) != len(y.keys) {
			return false
		}
		for i, k := range x.keys {
			v, ok := y.get(k)
			if !ok || !rbEq(x.vals[i], v) {
				return false
			}
		}
		return true
	case *rbClass:
		y, ok := b.(*rbClass)
		return ok && x.name == y.name
	case *rbVersion:
		c, ok := compareVersion(x, b)
		return ok && c == 0
	case *rbRange:
		y, ok := b.(*rbRange)
		return ok && rbEq(x.lo, y.lo) && rbEq(x.hi, y.hi) && x.excl == y.excl
	}
	return a == b
}

// rbCmp is <=>; ok is false when the values don't compare.
// cmp is rbCmp that also orders Brewfile-defined objects by their <=>.
func (in *rbInterp) cmp(a, b rbValue) (int, bool) {
	if o, ok := a.(*rbInstance); ok {
		if m := o.cls.findIMethod("<=>"); m != nil {
			v, ok := in.callMethod(m, o, []rbValue{b}, nil, 0).(int64)
			return int(v), ok
		}
		return 0, false
	}
	if x, ok := a.(*rbArray); ok {
		if y, ok := b.(*rbArray); ok {
			for i := 0; i < len(x.v) && i < len(y.v); i++ {
				if c, ok := in.cmp(x.v[i], y.v[i]); !ok || c != 0 {
					return c, ok
				}
			}
			return rbCmp(int64(len(x.v)), int64(len(y.v)))
		}
	}
	return rbCmp(a, b)
}

func rbCmp(a, b rbValue) (int, bool) {
	cmp := func(x, y float64) int {
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
		return 0
	}
	switch x := a.(type) {
	case int64:
		switch y := b.(type) {
		case int64:
			return cmp(float64(x), float64(y)), true
		case float64:
			return cmp(float64(x), y), true
		}
	case float64:
		switch y := b.(type) {
		case int64:
			return cmp(x, float64(y)), true
		case float64:
			return cmp(x, y), true
		}
	case string:
		if y, ok := b.(string); ok {
			return strings.Compare(x, y), true
		}
	case rbSym:
		if y, ok := b.(rbSym); ok {
			return strings.Compare(string(x), string(y)), true
		}
	case *rbArray:
		if y, ok := b.(*rbArray); ok {
			for i := 0; i < len(x.v) && i < len(y.v); i++ {
				c, ok := rbCmp(x.v[i], y.v[i])
				if !ok || c != 0 {
					return c, ok
				}
			}
			return cmp(float64(len(x.v)), float64(len(y.v))), true
		}
	case *rbVersion:
		return compareVersion(x, b)
	}
	return 0, false
}

// --- versions (MacOS.version, Gem::Version) ------------------------------------

type rbVersion struct{ s string }

func versionParts(s string) []int {
	var out []int
	for _, p := range strings.Split(s, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			break
		}
		out = append(out, n)
	}
	return out
}

func compareVersion(a *rbVersion, other rbValue) (int, bool) {
	var bs string
	switch y := other.(type) {
	case *rbVersion:
		bs = y.s
	case string:
		bs = y
	case rbSym:
		major := homebrew.MacosMajorFor(string(y))
		if major == 0 {
			if v, ok := oldMacOS[string(y)]; ok {
				bs = v
			} else {
				return 0, false
			}
		} else {
			bs = strconv.Itoa(major)
		}
	case int64:
		bs = strconv.FormatInt(y, 10)
	case float64:
		bs = strconv.FormatFloat(y, 'f', -1, 64)
	default:
		return 0, false
	}
	if a.s == "" || bs == "" {
		return 0, false
	}
	x, y := versionParts(a.s), versionParts(bs)
	for i := 0; i < len(x) || i < len(y); i++ {
		var p, q int
		if i < len(x) {
			p = x[i]
		}
		if i < len(y) {
			q = y[i]
		}
		switch {
		case p < q:
			return -1, true
		case p > q:
			return 1, true
		}
	}
	return 0, true
}

// stripPatch is Homebrew's MacOSVersion#strip_patch: the major version on
// macOS 11 and later (14.6.1 -> 14), major.minor before (10.15.7 -> 10.15).
func stripPatch(v string) string {
	p := versionParts(v)
	switch {
	case len(p) == 0:
		return v
	case p[0] >= 11:
		return strconv.Itoa(p[0])
	case len(p) >= 2:
		return fmt.Sprintf("%d.%d", p[0], p[1])
	}
	return v
}

var oldMacOS = map[string]string{
	"mojave": "10.14", "high_sierra": "10.13", "sierra": "10.12", "el_capitan": "10.11",
}

// --- regexps ------------------------------------------------------------------

type rbRegexpV struct {
	re    rbRe
	src   string
	flags string
}

func (in *rbInterp) regexp(src, flags string, line int) rbValue {
	goSrc := src
	for from, to := range map[string]string{`\h`: `[0-9a-fA-F]`, `\H`: `[^0-9a-fA-F]`, `\Z`: `\z`} {
		goSrc = strings.ReplaceAll(goSrc, from, to)
	}
	prefix := "(?m"
	if strings.Contains(flags, "i") {
		prefix += "i"
	}
	if strings.Contains(flags, "m") {
		prefix += "s"
	}
	if strings.Contains(flags, "x") {
		goSrc = stripExtended(goSrc)
	}
	re, err := compileRe(prefix, goSrc, src, flags)
	if err != nil {
		return in.gap(line, fmt.Sprintf("the regular expression /%s/", src))
	}
	return &rbRegexpV{re: re, src: src, flags: flags}
}

func stripExtended(s string) string {
	var b strings.Builder
	inClass := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			b.WriteByte(c)
			b.WriteByte(s[i+1])
			i++
		case c == '[':
			inClass = true
			b.WriteByte(c)
		case c == ']':
			inClass = false
			b.WriteByte(c)
		case !inClass && (c == ' ' || c == '\t' || c == '\n'):
		case !inClass && c == '#':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func (in *rbInterp) toRegexp(v rbValue, line int) *rbRegexpV {
	switch x := v.(type) {
	case *rbRegexpV:
		return x
	case string:
		return &rbRegexpV{re: regexp.MustCompile(regexp.QuoteMeta(x)), src: regexp.QuoteMeta(x)}
	}
	return nil
}

func (in *rbInterp) match(re *rbRegexpV, s string) rbValue {
	m := re.re.FindStringSubmatchIndex(s)
	if m == nil {
		in.gvars["$~"] = nil
		return nil
	}
	md := &rbMatch{names: re.re.SubexpNames()}
	for i := 0; i < len(m); i += 2 {
		if m[i] < 0 {
			md.groups = append(md.groups, nil)
		} else {
			md.groups = append(md.groups, s[m[i]:m[i+1]])
		}
	}
	in.gvars["$~"] = md
	return md
}

// --- ranges -------------------------------------------------------------------

func rangeItems(r *rbRange) ([]rbValue, bool) {
	lo, ok1 := r.lo.(int64)
	hi, ok2 := r.hi.(int64)
	if !ok1 || !ok2 {
		ls, ok1 := r.lo.(string)
		hs, ok2 := r.hi.(string)
		if ok1 && ok2 && len(ls) == 1 && len(hs) == 1 {
			var out []rbValue
			for c := ls[0]; c <= hs[0]; c++ {
				if r.excl && c == hs[0] {
					break
				}
				out = append(out, string(c))
				if c == 255 {
					break
				}
			}
			return out, true
		}
		return nil, false
	}
	if r.excl {
		hi--
	}
	if hi-lo > 1_000_000 {
		return nil, false
	}
	var out []rbValue
	for i := lo; i <= hi; i++ {
		out = append(out, i)
	}
	return out, true
}

func (in *rbInterp) rangeIncludes(r *rbRange, v rbValue) rbValue {
	if u, ok := v.(*rbUnknown); ok {
		return u
	}
	if r.lo != nil {
		c, ok := in.cmp(r.lo, v)
		if v2, isV := r.lo.(*rbVersion); isV {
			c, ok = compareVersion(v2, v)
		} else if vv, isV := v.(*rbVersion); isV {
			c, ok = compareVersion(vv, r.lo)
			c = -c
		}
		if !ok || c > 0 {
			return false
		}
	}
	if r.hi != nil {
		c, ok := in.cmp(v, r.hi)
		if vv, isV := v.(*rbVersion); isV {
			c, ok = compareVersion(vv, r.hi)
		}
		if !ok || c > 0 || (r.excl && c == 0) {
			return false
		}
	}
	return true
}

// iterate lists what `each` would yield.
func (in *rbInterp) iterate(v rbValue, line int) ([]rbValue, bool) {
	switch x := v.(type) {
	case *rbArray:
		return append([]rbValue(nil), x.v...), true
	case *rbHash:
		return toArray(x), true
	case *rbRange:
		if items, ok := rangeItems(x); ok {
			return items, true
		}
	case nil:
		in.raise("NoMethodError", line, "undefined method 'each' for nil")
	case *rbUnknown:
		return nil, false
	}
	in.gap(line, "iterating over "+className(v))
	return nil, false
}

// --- format -------------------------------------------------------------------

var formatRe = regexp.MustCompile(`%([-+ 0#]*)(\*|\d+)?(?:\.(\d+))?([sdifgeExXobpc%])|%<(\w+)>([-+ 0#]*)(\d+)?(?:\.(\d+))?([sdifgeExXobp])|%\{(\w+)\}`)

func (in *rbInterp) format(f string, args []rbValue, line int) string {
	i := 0
	next := func() rbValue {
		if i >= len(args) {
			in.raise("ArgumentError", line, "too few arguments")
		}
		v := args[i]
		i++
		return v
	}
	named := func(k string) rbValue {
		if len(args) > 0 {
			if h, ok := args[0].(*rbHash); ok {
				if v, ok := h.get(rbSym(k)); ok {
					return v
				}
			}
		}
		in.raise("KeyError", line, "key<%s> not found", k)
		return nil
	}
	conv := func(flags, width, prec, verb string, v rbValue) string {
		spec := "%" + flags + width
		if prec != "" {
			spec += "." + prec
		}
		switch verb {
		case "s":
			return fmt.Sprintf(spec+"s", in.toS(v))
		case "p":
			return fmt.Sprintf(spec+"s", rbInspect(v))
		case "d", "i":
			return fmt.Sprintf(spec+"d", toInt(v))
		case "f", "g", "e", "E":
			return fmt.Sprintf(spec+verb, toFloat(v))
		case "x", "X", "o", "b":
			return fmt.Sprintf(spec+verb, toInt(v))
		case "c":
			if s, ok := v.(string); ok && s != "" {
				return s[:1]
			}
			return string(rune(toInt(v)))
		}
		return ""
	}
	return formatRe.ReplaceAllStringFunc(f, func(m string) string {
		sm := formatRe.FindStringSubmatch(m)
		switch {
		case sm[10] != "":
			return in.toS(named(sm[10]))
		case sm[5] != "":
			return conv(sm[6], sm[7], sm[8], sm[9], named(sm[5]))
		case sm[4] == "%":
			return "%"
		}
		width := sm[2]
		if width == "*" {
			width = strconv.FormatInt(toInt(next()), 10)
		}
		return conv(sm[1], width, sm[3], sm[4], next())
	})
}

func toInt(v rbValue) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	case string:
		n, _ := strconv.ParseInt(leadingNumber(x, false), 10, 64)
		return n
	case nil:
		return 0
	}
	return 0
}

func toFloat(v rbValue) float64 {
	switch x := v.(type) {
	case int64:
		return float64(x)
	case float64:
		return x
	case string:
		f, _ := strconv.ParseFloat(leadingNumber(x, true), 64)
		return f
	}
	return 0
}

// leadingNumber is the numeric prefix Ruby's to_i/to_f read.
func leadingNumber(s string, float bool) string {
	s = strings.TrimLeft(s, " \t\n")
	end := 0
	if end < len(s) && (s[end] == '-' || s[end] == '+') {
		end++
	}
	dot := false
	for end < len(s) {
		c := s[end]
		switch {
		case c >= '0' && c <= '9', c == '_':
		case c == '.' && float && !dot:
			dot = true
		default:
			return strings.ReplaceAll(s[:end], "_", "")
		}
		end++
	}
	return strings.ReplaceAll(s[:end], "_", "")
}

// --- method dispatch ----------------------------------------------------------

var objectMethods = map[string]bool{
	"nil?": true, "is_a?": true, "kind_of?": true, "instance_of?": true, "class": true, "to_s": true,
	"inspect": true, "frozen?": true, "freeze": true, "dup": true, "clone": true, "tap": true,
	"then": true, "yield_self": true, "itself": true, "==": true, "!=": true, "equal?": true,
	"eql?": true, "===": true, "=~": true, "!": true, "respond_to?": true, "send": true,
	"public_send": true, "__send__": true, "hash": true, "object_id": true, "instance_variable_get": true,
}

func (in *rbInterp) call(recv rbValue, name string, args []rbValue, blk *rbProc, line int) (result rbValue) {
	in.tick(line)
	// builtins give up on an argument they can't evaluate by panicking with
	// it; the call's result is then unknown too
	defer func() {
		if r := recover(); r != nil {
			if u, ok := r.(*rbUnknown); ok {
				result = u
				return
			}
			if _, ok := r.(runtime.Error); ok {
				// a builtin indexed past the arguments it was given
				in.raise("ArgumentError", line, "wrong number of arguments (given %d) for %s#%s", len(args), className(recv), name)
			}
			panic(r)
		}
	}()
	if u, ok := recv.(*rbUnknown); ok {
		return u
	}
	if v, ok := in.callUser(recv, name, args, blk, line); ok {
		return v
	}
	if v, ok := in.callTyped(recv, name, args, blk, line); ok {
		return v
	}
	if v, ok := in.callObject(recv, name, args, blk, line); ok {
		return v
	}
	if m := in.builtinExt(recv, name); m != nil {
		return in.callMethod(m, recv, args, blk, line)
	}
	if recv == nil {
		in.raise("NoMethodError", line, "undefined method '%s' for nil", name)
	}
	return in.gap(line, fmt.Sprintf("%s#%s", className(recv), name))
}

// builtinExt is a method formula_build.rb adds to a built-in type (Array's
// to_set, Hash's to_yaml) in a Misebrew<Type>Ext module; nil outside a
// formula's install, test and post_install code.
func (in *rbInterp) builtinExt(recv rbValue, name string) *rbMethod {
	if in.run == nil {
		return nil
	}
	var chain []string
	switch recv.(type) {
	case string:
		chain = []string{"String"}
	case *rbArray:
		chain = []string{"Array", "Enumerable"}
	case *rbHash:
		chain = []string{"Hash", "Enumerable"}
	case *rbRange:
		chain = []string{"Range", "Enumerable"}
	case *rbEnum:
		chain = []string{"Enumerable"}
	case int64:
		chain = []string{"Integer", "Numeric"}
	case float64:
		chain = []string{"Float", "Numeric"}
	case rbSym:
		chain = []string{"Symbol"}
	case nil:
		chain = []string{"NilClass"}
	}
	for _, n := range append(chain, "Object") {
		if c, ok := in.consts["Misebrew"+n+"Ext"].(*rbUserClass); ok {
			if m := c.findIMethod(name); m != nil {
				return m
			}
		}
	}
	return nil
}

func (in *rbInterp) callTyped(recv rbValue, name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	switch x := recv.(type) {
	case *rbEnum:
		return in.enumMethod(x, name, args, blk, line), true
	case string:
		return in.stringMethod(x, name, args, blk, line)
	case rbSym:
		return in.symbolMethod(x, name, args, blk, line)
	case int64, float64:
		return in.numberMethod(recv, name, args, blk, line)
	case *rbArray:
		return in.arrayMethod(x, name, args, blk, line)
	case *rbHash:
		return in.hashMethod(x, name, args, blk, line)
	case *rbRange:
		return in.rangeMethod(x, name, args, blk, line)
	case *rbProc:
		switch name {
		case "call", "()", "yield", "[]", "===":
			return in.callProc(x, args, blk), true
		case "to_proc":
			return x, true
		case "lambda?":
			return x.lambda, true
		case "arity":
			if x.blk != nil && x.blk.params != nil {
				return int64(len(x.blk.params.req)), true
			}
			return int64(0), true
		case "parameters":
			// Proc#parameters: a proc's positional parameters are :opt, a lambda's :req
			out := &rbArray{}
			if x.blk == nil || x.blk.params == nil {
				return out, true
			}
			p := x.blk.params
			kind := rbSym("opt")
			if x.lambda {
				kind = "req"
			}
			pair := func(k rbSym, n string) {
				e := &rbArray{v: []rbValue{k}}
				if n != "" {
					e.v = append(e.v, rbSym(n))
				}
				out.v = append(out.v, e)
			}
			for _, n := range p.req {
				pair(kind, n)
			}
			for _, o := range p.opt {
				pair("opt", o.name)
			}
			if p.hasRest {
				pair("rest", p.rest)
			}
			for _, n := range p.post {
				pair(kind, n)
			}
			for _, k := range p.kw {
				if k.def == nil {
					pair("keyreq", k.name)
				} else {
					pair("key", k.name)
				}
			}
			if p.kwrest != "" {
				pair("keyrest", p.kwrest)
			}
			if p.block != "" {
				pair("block", p.block)
			}
			return out, true
		}
	case *rbClass:
		return in.classMethod(x, name, args, blk, line)
	case *rbRegexpV:
		switch name {
		case "options":
			// Regexp::IGNORECASE | EXTENDED | MULTILINE
			var o int64
			for f, bit := range map[byte]int64{'i': 1, 'x': 2, 'm': 4} {
				if strings.IndexByte(x.flags, f) >= 0 {
					o |= bit
				}
			}
			return o, true
		case "match?", "=~", "match", "===":
			if len(args) == 0 {
				break
			}
			var s string
			switch a := args[0].(type) {
			case string:
				s = a
			case rbSym:
				s = string(a)
			case nil:
				if name == "match?" || name == "===" {
					return false, true
				}
				return nil, true
			default:
				if name == "===" {
					return false, true
				}
				return in.gap(line, "matching a "+className(a)), true
			}
			switch name {
			case "match?", "===":
				return x.re.MatchString(s), true
			case "=~":
				if loc := x.re.FindStringIndex(s); loc != nil {
					in.match(x, s)
					return int64(len([]rune(s[:loc[0]]))), true
				}
				return nil, true
			}
			return in.match(x, s), true
		case "source", "to_s":
			return x.src, true
		}
	case *rbMatch:
		switch name {
		case "[]":
			if len(args) == 1 {
				if i, ok := args[0].(int64); ok {
					if int(i) < len(x.groups) && i >= 0 {
						return x.groups[i], true
					}
					return nil, true
				}
				n := in.toS(args[0])
				for i, name := range x.names {
					if name == n && i < len(x.groups) {
						return x.groups[i], true
					}
				}
				in.raise("IndexError", line, "undefined group name reference: %s", n)
			}
		case "named_captures":
			h := newHash()
			for i, name := range x.names {
				if name != "" && i < len(x.groups) {
					h.set(name, x.groups[i])
				}
			}
			return h, true
		case "names":
			out := &rbArray{}
			for _, name := range x.names {
				if name != "" {
					out.v = append(out.v, name)
				}
			}
			return out, true
		case "pre_match", "post_match":
			return in.gap(line, "MatchData#"+name), true
		case "captures":
			return &rbArray{v: append([]rbValue(nil), x.groups[1:]...)}, true
		case "to_a":
			return &rbArray{v: append([]rbValue(nil), x.groups...)}, true
		case "to_s":
			return in.toS(x), true
		}
	case *rbVersion:
		switch name {
		case "<", "<=", ">", ">=", "==", "<=>", "!=":
			if len(args) != 1 {
				break
			}
			c, ok := compareVersion(x, args[0])
			if !ok {
				if name == "==" {
					return false, true
				}
				if name == "<=>" {
					return nil, true
				}
				if x.s == "" {
					return false, true
				}
				in.raise("ArgumentError", line, "comparison of %s with %s failed", className(x), rbInspect(args[0]))
			}
			switch name {
			case "<":
				return c < 0, true
			case "<=":
				return c <= 0, true
			case ">":
				return c > 0, true
			case ">=":
				return c >= 0, true
			case "==":
				return c == 0, true
			case "!=":
				return c != 0, true
			}
			return int64(c), true
		case "between?":
			if len(args) == 2 {
				a, ok1 := compareVersion(x, args[0])
				b, ok2 := compareVersion(x, args[1])
				return ok1 && ok2 && a >= 0 && b <= 0, true
			}
		case "to_s", "to_str":
			return x.s, true
		case "to_f":
			f, _ := strconv.ParseFloat(strings.Join(strings.SplitN(x.s, ".", 3)[:min(2, len(strings.SplitN(x.s, ".", 3)))], "."), 64)
			return f, true
		case "to_i", "major":
			p := versionParts(x.s)
			if len(p) == 0 {
				return int64(0), true
			}
			return int64(p[0]), true
		case "minor":
			p := versionParts(x.s)
			if len(p) < 2 {
				return int64(0), true
			}
			return int64(p[1]), true
		case "to_sym":
			if n := homebrew.MacosMajorFor(x.s); n > 0 {
				if c := homebrew.MacosCodename(n); c != "" {
					return rbSym(c), true
				}
			}
			return rbSym(x.s), true
		case "null?":
			return x.s == "", true
		case "pretty_name":
			if n := homebrew.MacosMajorFor(x.s); n > 0 {
				c := homebrew.MacosCodename(n)
				parts := strings.Split(c, "_")
				for i, p := range parts {
					if p != "" {
						parts[i] = strings.ToUpper(p[:1]) + p[1:]
					}
				}
				return strings.Join(parts, " "), true
			}
			return x.s, true
		}
		if strings.HasSuffix(name, "?") {
			// MacOS.version.sonoma? style predicates
			want := strings.TrimSuffix(name, "?")
			if n := homebrew.MacosMajorFor(want); n > 0 {
				c, ok := compareVersion(x, rbSym(want))
				return ok && c == 0, true
			}
		}
	case *rbError:
		switch name {
		case "message", "to_s":
			return x.msg, true
		case "full_message":
			return x.message(), true
		case "class":
			return &rbClass{x.class}, true
		case "backtrace":
			return &rbArray{}, true
		}
	case *rbStatus:
		switch name {
		case "success?":
			return x.code == 0, true
		case "exitstatus", "to_i":
			return int64(x.code), true
		case "exited?":
			return true, true
		case "pid":
			return int64(0), true
		}
	case *rbObject:
		if kernelMethods[name] && !objectMethods[name] {
			return in.callSelf(name, args, blk, line, newScope(nil, nil)), true
		}
	}
	return nil, false
}

func (in *rbInterp) callObject(recv rbValue, name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	arg := func() rbValue {
		if len(args) == 0 {
			in.raise("ArgumentError", line, "wrong number of arguments (given 0, expected 1)")
		}
		return args[0]
	}
	switch name {
	case "blank?", "present?":
		// Homebrew's Object#blank?: nil, false and empty things are blank
		blank := recv == nil || recv == false
		if s, ok := recv.(string); ok {
			blank = strings.TrimSpace(s) == ""
		}
		if name == "blank?" {
			return blank, true
		}
		return !blank, true
	case "presence":
		if recv == nil || recv == false {
			return nil, true
		}
		return recv, true
	case "to_json":
		return in.jsonGenerate(recv, false, line), true
	case "method", "public_method":
		m := in.toS(arg())
		return &rbProc{lambda: true, native: func(a []rbValue, b *rbProc) rbValue { return in.call(recv, m, a, b, line) }}, true
	case "nil?":
		return recv == nil, true
	case "is_a?", "kind_of?", "instance_of?":
		if uc, ok := arg().(*rbUserClass); ok {
			// builtin values are not instances of a Brewfile's classes,
			// except errors of its exception classes
			if e, isErr := recv.(*rbError); isErr {
				return in.errorIsA(e.class, uc.name), true
			}
			return false, true
		}
		c, ok := arg().(*rbClass)
		if !ok {
			in.raise("TypeError", line, "class or module required")
		}
		if name == "instance_of?" {
			return className(recv) == c.name, true
		}
		return in.isA(recv, c.name), true
	case "class":
		return &rbClass{className(recv)}, true
	case "to_s":
		return in.toS(recv), true
	case "inspect":
		return rbInspect(recv), true
	case "frozen?":
		switch x := recv.(type) {
		case *rbArray:
			return x.frozen, true
		case *rbHash:
			return false, true
		}
		return true, true
	case "freeze", "itself", "dup", "clone", "presence_in":
		if name == "dup" || name == "clone" {
			switch x := recv.(type) {
			case *rbArray:
				return &rbArray{v: append([]rbValue(nil), x.v...)}, true
			case *rbHash:
				return x.dup(), true
			}
		}
		if a, ok := recv.(*rbArray); ok && name == "freeze" {
			a.frozen = true
		}
		return recv, true
	case "tap":
		if blk != nil {
			in.callProc(blk, []rbValue{recv}, nil)
		}
		return recv, true
	case "then", "yield_self":
		if blk == nil {
			return recv, true
		}
		return in.callProc(blk, []rbValue{recv}, nil), true
	case "==", "eql?", "equal?":
		if u, ok := arg().(*rbUnknown); ok {
			return u, true
		}
		return rbEq(recv, arg()), true
	case "!=":
		if u, ok := arg().(*rbUnknown); ok {
			return u, true
		}
		return !rbEq(recv, arg()), true
	case "===":
		return in.caseEq(recv, arg(), line), true
	case "=~":
		return nil, true
	case "!":
		return !truthy(recv), true
	case "respond_to?":
		probe := in.toS(arg())
		switch probe {
		case "each", "map":
			switch recv.(type) {
			case *rbArray, *rbHash, *rbRange:
				return true, true
			}
			return false, true
		}
		if typeResponds(recv, probe) {
			return true, true
		}
		return objectMethods[probe], true
	case "send", "public_send", "__send__":
		return in.call(recv, in.toS(arg()), args[1:], blk, line), true
	case "hash", "object_id":
		return int64(len(hashKey(recv))), true
	case "<=>":
		c, ok := in.cmp(recv, arg())
		if !ok {
			return nil, true
		}
		return int64(c), true
	case "to_a":
		if recv == nil {
			return &rbArray{}, true
		}
	case "to_h":
		if recv == nil {
			return newHash(), true
		}
	case "to_i":
		if recv == nil {
			return int64(0), true
		}
	case "to_f":
		if recv == nil {
			return 0.0, true
		}
	case "&":
		if b, ok := recv.(bool); ok || recv == nil {
			return b && truthy(arg()), true
		}
	case "|":
		if b, ok := recv.(bool); ok || recv == nil {
			return b || truthy(arg()), true
		}
	case "^":
		if b, ok := recv.(bool); ok || recv == nil {
			return b != truthy(arg()), true
		}
	case "empty?":
		if recv == nil {
			break
		}
	}
	return nil, false
}

// --- String -------------------------------------------------------------------

func (in *rbInterp) stringMethod(s, name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	argS := func(i int) string {
		if i >= len(args) {
			in.raise("ArgumentError", line, "wrong number of arguments (given %d, expected %d)", len(args), i+1)
		}
		switch a := args[i].(type) {
		case string:
			return a
		case *rbUnknown:
			panic(a)
		}
		in.raise("TypeError", line, "no implicit conversion of %s into String", className(args[i]))
		return ""
	}
	for _, a := range args {
		if u, ok := a.(*rbUnknown); ok {
			return u, true
		}
	}
	switch name {
	case "+":
		return s + argS(0), true
	case "*":
		return strings.Repeat(s, int(max(toInt(args[0]), 0))), true
	case "%":
		if a, ok := args[0].(*rbArray); ok {
			return in.format(s, a.v, line), true
		}
		return in.format(s, args, line), true
	case "<<", "concat":
		var b strings.Builder
		b.WriteString(s)
		for _, a := range args {
			b.WriteString(in.toS(a))
		}
		return b.String(), true
	case "<", "<=", ">", ">=":
		o, ok := args[0].(string)
		if !ok {
			in.raise("ArgumentError", line, "comparison of String with %s failed", className(args[0]))
		}
		c := strings.Compare(s, o)
		return map[string]bool{"<": c < 0, "<=": c <= 0, ">": c > 0, ">=": c >= 0}[name], true
	case "=~":
		re := in.toRegexp(args[0], line)
		if re == nil {
			in.raise("TypeError", line, "wrong argument type %s (expected Regexp)", className(args[0]))
		}
		return in.call(re, "=~", []rbValue{s}, nil, line), true
	case "match", "match?":
		re := in.toRegexp(args[0], line)
		if re == nil {
			return nil, false
		}
		return in.call(re, name, []rbValue{s}, nil, line), true
	case "[]", "slice":
		return in.stringIndex(s, args, line), true
	case "include?":
		return strings.Contains(s, argS(0)), true
	case "start_with?":
		for _, a := range args {
			if re, ok := a.(*rbRegexpV); ok {
				if loc := re.re.FindStringIndex(s); loc != nil && loc[0] == 0 {
					return true, true
				}
				continue
			}
			if strings.HasPrefix(s, in.toS(a)) {
				return true, true
			}
		}
		return false, true
	case "end_with?":
		for _, a := range args {
			if strings.HasSuffix(s, in.toS(a)) {
				return true, true
			}
		}
		return false, true
	case "downcase":
		return strings.ToLower(s), true
	case "upcase":
		return strings.ToUpper(s), true
	case "capitalize":
		if s == "" {
			return s, true
		}
		r := []rune(strings.ToLower(s))
		r[0] = unicode.ToUpper(r[0])
		return string(r), true
	case "swapcase":
		r := []rune(s)
		for i, c := range r {
			if unicode.IsUpper(c) {
				r[i] = unicode.ToLower(c)
			} else {
				r[i] = unicode.ToUpper(c)
			}
		}
		return string(r), true
	case "strip":
		return strings.Trim(s, " \t\n\r\f\v\x00"), true
	case "lstrip":
		return strings.TrimLeft(s, " \t\n\r\f\v\x00"), true
	case "rstrip":
		return strings.TrimRight(s, " \t\n\r\f\v\x00"), true
	case "chomp":
		if len(args) == 1 {
			return strings.TrimSuffix(s, argS(0)), true
		}
		if strings.HasSuffix(s, "\r\n") {
			return s[:len(s)-2], true
		}
		return strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r"), true
	case "chop":
		if r := []rune(s); len(r) > 0 {
			return string(r[:len(r)-1]), true
		}
		return s, true
	case "chars":
		a := &rbArray{}
		for _, r := range s {
			a.v = append(a.v, string(r))
		}
		return a, true
	case "lines", "each_line":
		a := &rbArray{}
		rest := s
		for rest != "" {
			i := strings.IndexByte(rest, '\n')
			if i < 0 {
				a.v = append(a.v, rest)
				break
			}
			a.v = append(a.v, rest[:i+1])
			rest = rest[i+1:]
		}
		if name == "each_line" && blk != nil {
			for _, l := range a.v {
				in.callProc(blk, []rbValue{l}, nil)
			}
			return s, true
		}
		return a, true
	case "split":
		return in.split(s, args, line), true
	case "length", "size":
		return int64(len([]rune(s))), true
	case "bytesize":
		return int64(len(s)), true
	case "empty?":
		return s == "", true
	case "to_s", "to_str":
		return s, true
	case "to_sym", "intern":
		return rbSym(s), true
	case "to_i":
		return toInt(s), true
	case "to_f":
		return toFloat(s), true
	case "sub", "gsub", "sub!", "gsub!":
		return in.substitute(s, name, args, blk, line), true
	case "tr", "delete", "squeeze", "count":
		return in.trLike(s, name, args, line), true
	case "reverse":
		r := []rune(s)
		for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
			r[i], r[j] = r[j], r[i]
		}
		return string(r), true
	case "casecmp?":
		return strings.EqualFold(s, argS(0)), true
	case "casecmp":
		return int64(strings.Compare(strings.ToLower(s), strings.ToLower(argS(0)))), true
	case "ljust", "rjust", "center":
		w := int(toInt(args[0]))
		pad := " "
		if len(args) > 1 {
			pad = argS(1)
		}
		n := w - len([]rune(s))
		if n <= 0 || pad == "" {
			return s, true
		}
		mk := func(k int) string { return strings.Repeat(pad, k/len(pad)+1)[:k] }
		switch name {
		case "ljust":
			return s + mk(n), true
		case "rjust":
			return mk(n) + s, true
		}
		return mk(n/2) + s + mk(n-n/2), true
	case "each_char":
		if blk != nil {
			for _, r := range s {
				in.callProc(blk, []rbValue{string(r)}, nil)
			}
		}
		return s, true
	case "ord":
		if s == "" {
			in.raise("ArgumentError", line, "empty string")
		}
		return int64([]rune(s)[0]), true
	case "hex":
		n, _ := strconv.ParseInt(strings.TrimPrefix(strings.ToLower(s), "0x"), 16, 64)
		return n, true
	case "succ", "next":
		return s, false
	case "unpack1", "unpack", "encoding", "force_encoding", "encode", "b", "unicode_normalize", "scrub":
		if name == "force_encoding" || name == "encode" || name == "b" || name == "unicode_normalize" || name == "scrub" {
			return s, true
		}
		return nil, false
	case "shellescape":
		return shellEscape(s), true
	case "==", "eql?":
		return rbEq(s, args[0]), true
	case "hash":
		return nil, false
	case "between?":
		a, b := argS(0), argS(1)
		return s >= a && s <= b, true
	case "scan":
		re := in.toRegexp(args[0], line)
		out := &rbArray{}
		for _, m := range re.re.FindAllStringSubmatch(s, -1) {
			var v rbValue = m[0]
			if len(m) > 1 {
				g := &rbArray{}
				for _, x := range m[1:] {
					g.v = append(g.v, x)
				}
				v = g
			}
			if blk != nil {
				in.callProc(blk, []rbValue{v}, nil)
			} else {
				out.v = append(out.v, v)
			}
		}
		if blk != nil {
			return s, true
		}
		return out, true
	case "index", "rindex":
		sub := argS(0)
		i := strings.Index(s, sub)
		if name == "rindex" {
			i = strings.LastIndex(s, sub)
		}
		if i < 0 {
			return nil, true
		}
		return int64(len([]rune(s[:i]))), true
	case "prepend":
		return argS(0) + s, true
	case "delete_prefix":
		return strings.TrimPrefix(s, argS(0)), true
	case "delete_suffix":
		return strings.TrimSuffix(s, argS(0)), true
	case "each_with_index", "map", "each":
		return nil, false
	case "upto":
		return nil, false
	case "unpack1_":
		return nil, false
	case "freeze":
		return s, true
	case "dup", "+@", "-@", "itself":
		return s, true
	case "squish":
		return strings.Join(strings.Fields(s), " "), true
	case "blank?":
		return strings.TrimSpace(s) == "", true
	case "present?":
		return strings.TrimSpace(s) != "", true
	}
	return nil, false
}

func shellEscape(s string) string {
	if s == "" {
		return "''"
	}
	var b strings.Builder
	for _, r := range s {
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_-.,:+/@", r)) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (in *rbInterp) stringIndex(s string, args []rbValue, line int) rbValue {
	r := []rune(s)
	n := int64(len(r))
	norm := func(i int64) int64 {
		if i < 0 {
			i += n
		}
		return i
	}
	switch a := args[0].(type) {
	case int64:
		if len(args) == 2 {
			start, l := norm(a), toInt(args[1])
			if start < 0 || start > n || l < 0 {
				return nil
			}
			end := min(start+l, n)
			return string(r[start:end])
		}
		i := norm(a)
		if i < 0 || i >= n {
			return nil
		}
		return string(r[i])
	case *rbRange:
		lo, hi := int64(0), n-1
		if a.lo != nil {
			lo = norm(toInt(a.lo))
		}
		if a.hi != nil {
			hi = norm(toInt(a.hi))
			if a.excl {
				hi--
			}
		}
		if lo < 0 || lo > n {
			return nil
		}
		if hi >= n {
			hi = n - 1
		}
		if hi < lo {
			return ""
		}
		return string(r[lo : hi+1])
	case string:
		if strings.Contains(s, a) {
			return a
		}
		return nil
	case *rbRegexpV:
		m := in.match(a, s)
		if m == nil {
			return nil
		}
		idx := int64(0)
		if len(args) > 1 {
			idx = toInt(args[1])
		}
		md := m.(*rbMatch)
		if int(idx) < len(md.groups) {
			return md.groups[idx]
		}
		return nil
	}
	in.raise("TypeError", line, "no implicit conversion of %s into Integer", className(args[0]))
	return nil
}

func (in *rbInterp) split(s string, args []rbValue, line int) rbValue {
	out := &rbArray{}
	limit := -1
	if len(args) > 1 {
		limit = int(toInt(args[1]))
		if limit == 0 {
			limit = -1
		}
	}
	var parts []string
	if len(args) == 0 || args[0] == nil || args[0] == " " {
		if limit > 0 {
			trimmed := strings.TrimLeft(s, " \t\n\r\f\v")
			parts = regexp.MustCompile(`[ \t\n\r\f\v]+`).Split(trimmed, limit)
		} else {
			parts = strings.Fields(s)
		}
	} else if re, ok := args[0].(*rbRegexpV); ok {
		parts = re.re.Split(s, limit)
	} else {
		sep := in.toS(args[0])
		if sep == "" {
			for _, r := range s {
				parts = append(parts, string(r))
			}
		} else {
			parts = strings.SplitN(s, sep, limit)
		}
	}
	if limit < 0 {
		for len(parts) > 0 && parts[len(parts)-1] == "" {
			parts = parts[:len(parts)-1]
		}
	}
	for _, p := range parts {
		out.v = append(out.v, p)
	}
	return out
}

func (in *rbInterp) substitute(s, name string, args []rbValue, blk *rbProc, line int) rbValue {
	if len(args) == 0 {
		in.raise("ArgumentError", line, "wrong number of arguments")
	}
	re := in.toRegexp(args[0], line)
	if re == nil {
		in.raise("TypeError", line, "wrong argument type %s (expected Regexp)", className(args[0]))
	}
	global := strings.HasPrefix(name, "gsub")
	var hashRepl *rbHash
	repl := ""
	if len(args) > 1 {
		if h, ok := args[1].(*rbHash); ok {
			hashRepl = h
		} else {
			repl = in.toS(args[1])
		}
	} else if blk == nil {
		return in.gap(line, "an enumerator from "+name)
	}
	done := false
	result := re.re.ReplaceAllStringFunc(s, func(m string) string {
		if done {
			return m
		}
		if !global {
			done = true
		}
		sm := re.re.FindStringSubmatch(m)
		switch {
		case hashRepl != nil:
			v, _ := hashRepl.get(m)
			return in.toS(v)
		case len(args) > 1:
			return expandRepl(repl, sm)
		}
		md := &rbMatch{}
		for _, g := range sm {
			md.groups = append(md.groups, g)
		}
		in.gvars["$~"] = md
		return in.toS(in.callProc(blk, []rbValue{m}, nil))
	})
	if strings.HasSuffix(name, "!") && result == s {
		return nil
	}
	return result
}

// expandRepl expands \0..\9 and \k<name>-less backreferences in a sub/gsub
// replacement string.
func expandRepl(repl string, groups []string) string {
	var b strings.Builder
	for i := 0; i < len(repl); i++ {
		c := repl[i]
		if c == '\\' && i+1 < len(repl) {
			n := repl[i+1]
			switch {
			case n >= '0' && n <= '9':
				if g := int(n - '0'); g < len(groups) {
					b.WriteString(groups[g])
				}
				i++
				continue
			case n == '&':
				b.WriteString(groups[0])
				i++
				continue
			case n == '\\':
				b.WriteByte('\\')
				i++
				continue
			}
		}
		b.WriteByte(c)
	}
	return b.String()
}

func expandTrSet(set string) (chars []rune, negate bool) {
	r := []rune(set)
	if len(r) > 1 && r[0] == '^' {
		negate = true
		r = r[1:]
	}
	for i := 0; i < len(r); i++ {
		if i+2 < len(r) && r[i+1] == '-' {
			for c := r[i]; c <= r[i+2]; c++ {
				chars = append(chars, c)
			}
			i += 2
			continue
		}
		chars = append(chars, r[i])
	}
	return chars, negate
}

func (in *rbInterp) trLike(s, name string, args []rbValue, line int) rbValue {
	if len(args) == 0 {
		in.raise("ArgumentError", line, "wrong number of arguments")
	}
	from, neg := expandTrSet(in.toS(args[0]))
	inSet := func(c rune) bool {
		for _, f := range from {
			if f == c {
				return !neg
			}
		}
		return neg
	}
	var b strings.Builder
	switch name {
	case "count":
		n := 0
		for _, c := range s {
			if inSet(c) {
				n++
			}
		}
		return int64(n)
	case "delete":
		for _, c := range s {
			if !inSet(c) {
				b.WriteRune(c)
			}
		}
		return b.String()
	case "squeeze":
		var last rune = -1
		for _, c := range s {
			if c == last && inSet(c) {
				continue
			}
			b.WriteRune(c)
			last = c
		}
		return b.String()
	}
	if len(args) < 2 {
		in.raise("ArgumentError", line, "wrong number of arguments")
	}
	to, _ := expandTrSet(in.toS(args[1]))
	for _, c := range s {
		if !inSet(c) {
			b.WriteRune(c)
			continue
		}
		if len(to) == 0 {
			continue
		}
		idx := len(to) - 1
		if !neg {
			for i, f := range from {
				if f == c {
					idx = min(i, len(to)-1)
					break
				}
			}
		}
		b.WriteRune(to[idx])
	}
	return b.String()
}

// --- Symbol -------------------------------------------------------------------

func (in *rbInterp) symbolMethod(s rbSym, name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	switch name {
	case "to_s", "id2name", "name":
		return string(s), true
	case "to_sym":
		return s, true
	case "to_proc":
		n := string(s)
		return &rbProc{native: func(args []rbValue, _ *rbProc) rbValue {
			if len(args) == 0 {
				in.raise("ArgumentError", line, "no receiver given")
			}
			return in.call(args[0], n, args[1:], nil, line)
		}}, true
	case "length", "size", "upcase", "downcase", "capitalize", "start_with?", "end_with?", "empty?", "[]":
		v, ok := in.stringMethod(string(s), name, args, blk, line)
		if str, isStr := v.(string); isStr && (name == "upcase" || name == "downcase" || name == "capitalize") {
			return rbSym(str), ok
		}
		return v, ok
	case "<", "<=", ">", ">=":
		if o, ok := args[0].(rbSym); ok {
			c := strings.Compare(string(s), string(o))
			return map[string]bool{"<": c < 0, "<=": c <= 0, ">": c > 0, ">=": c >= 0}[name], true
		}
	}
	return nil, false
}

// --- numbers ------------------------------------------------------------------

func (in *rbInterp) numberMethod(recv rbValue, name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	i, isInt := recv.(int64)
	f := toFloat(recv)
	var other rbValue
	if len(args) > 0 {
		other = args[0]
		if u, ok := other.(*rbUnknown); ok {
			return u, true
		}
	}
	oi, oIsInt := other.(int64)
	_, oIsFloat := other.(float64)
	numeric := oIsInt || oIsFloat
	bothInt := isInt && oIsInt
	arith := func(fi func(a, b int64) int64, ff func(a, b float64) float64) (rbValue, bool) {
		if !numeric {
			in.raise("TypeError", line, "%s can't be coerced into %s", className(other), className(recv))
		}
		if bothInt {
			return fi(i, oi), true
		}
		return ff(f, toFloat(other)), true
	}
	switch name {
	case "+":
		return arith(func(a, b int64) int64 { return a + b }, func(a, b float64) float64 { return a + b })
	case "-":
		return arith(func(a, b int64) int64 { return a - b }, func(a, b float64) float64 { return a - b })
	case "*":
		return arith(func(a, b int64) int64 { return a * b }, func(a, b float64) float64 { return a * b })
	case "/", "div":
		if bothInt && oi == 0 {
			in.raise("ZeroDivisionError", line, "divided by 0")
		}
		return arith(func(a, b int64) int64 {
			q := a / b
			if (a%b != 0) && ((a < 0) != (b < 0)) {
				q--
			}
			return q
		}, func(a, b float64) float64 { return a / b })
	case "%", "modulo":
		if bothInt && oi == 0 {
			in.raise("ZeroDivisionError", line, "divided by 0")
		}
		return arith(func(a, b int64) int64 {
			m := a % b
			if m != 0 && (m < 0) != (b < 0) {
				m += b
			}
			return m
		}, func(a, b float64) float64 { return math.Mod(a, b) })
	case "**", "pow":
		if bothInt && oi >= 0 {
			r := int64(1)
			for k := int64(0); k < oi; k++ {
				r *= i
			}
			return r, true
		}
		return math.Pow(f, toFloat(other)), true
	case "-@":
		if isInt {
			return -i, true
		}
		return -f, true
	case "<", "<=", ">", ">=":
		c, ok := in.cmp(recv, other)
		if !ok {
			in.raise("ArgumentError", line, "comparison of %s with %s failed", className(recv), rbInspect(other))
		}
		return map[string]bool{"<": c < 0, "<=": c <= 0, ">": c > 0, ">=": c >= 0}[name], true
	case "to_s", "inspect":
		if isInt {
			if len(args) == 1 {
				return strconv.FormatInt(i, int(toInt(args[0]))), true
			}
			return strconv.FormatInt(i, 10), true
		}
		return formatFloat(f), true
	case "to_i", "to_int", "floor", "truncate":
		if isInt {
			return i, true
		}
		if name == "floor" {
			return int64(math.Floor(f)), true
		}
		return int64(f), true
	case "ceil":
		if isInt {
			return i, true
		}
		return int64(math.Ceil(f)), true
	case "round":
		if isInt {
			return i, true
		}
		if len(args) == 1 {
			p := math.Pow(10, toFloat(args[0]))
			return math.Round(f*p) / p, true
		}
		return int64(math.Round(f)), true
	case "to_f":
		return f, true
	case "abs":
		if isInt {
			if i < 0 {
				return -i, true
			}
			return i, true
		}
		return math.Abs(f), true
	case "zero?":
		return f == 0, true
	case "positive?":
		return f > 0, true
	case "negative?":
		return f < 0, true
	case "even?":
		return isInt && i%2 == 0, true
	case "odd?":
		return isInt && i%2 != 0, true
	case "succ", "next":
		return i + 1, isInt
	case "pred":
		return i - 1, isInt
	case "between?":
		a, ok1 := in.cmp(recv, args[0])
		b, ok2 := in.cmp(recv, args[1])
		return ok1 && ok2 && a >= 0 && b <= 0, true
	case "clamp":
		if c, ok := in.cmp(recv, args[0]); ok && c < 0 {
			return args[0], true
		}
		if c, ok := in.cmp(recv, args[1]); ok && c > 0 {
			return args[1], true
		}
		return recv, true
	case "times", "upto", "downto":
		if !isInt {
			return nil, false
		}
		lo, hi, step := int64(0), i-1, int64(1)
		switch name {
		case "upto":
			lo, hi = i, toInt(other)
		case "downto":
			lo, hi, step = i, toInt(other), -1
		}
		if blk == nil {
			return in.gap(line, "an enumerator from "+name), true
		}
		for k := lo; (step > 0 && k <= hi) || (step < 0 && k >= hi); k += step {
			in.tick(line)
			in.callProc(blk, []rbValue{k}, nil)
		}
		return recv, true
	case "&", "|", "^", "<<", ">>":
		if !bothInt {
			return nil, false
		}
		switch name {
		case "&":
			return i & oi, true
		case "|":
			return i | oi, true
		case "^":
			return i ^ oi, true
		case "<<":
			return i << uint(oi), true
		}
		return i >> uint(oi), true
	case "chr":
		return string(rune(i)), isInt
	case "digits":
		return nil, false
	case "nan?":
		return math.IsNaN(f), true
	case "integer?":
		return isInt, true
	}
	return nil, false
}

// --- Range --------------------------------------------------------------------

func (in *rbInterp) rangeMethod(r *rbRange, name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	switch name {
	case "include?", "member?", "cover?", "===":
		return in.rangeIncludes(r, args[0]), true
	case "first", "begin", "min":
		if len(args) == 1 && name == "first" {
			items, ok := rangeItems(r)
			if !ok {
				return nil, false
			}
			return &rbArray{v: items[:min(int(toInt(args[0])), len(items))]}, true
		}
		return r.lo, true
	case "last", "end", "max":
		if name == "max" && r.excl {
			if hi, ok := r.hi.(int64); ok {
				return hi - 1, true
			}
		}
		return r.hi, true
	case "exclude_end?":
		return r.excl, true
	}
	items, ok := rangeItems(r)
	if !ok {
		return nil, false
	}
	if name == "each" && blk != nil {
		for _, it := range items {
			in.tick(line)
			in.callProc(blk, []rbValue{it}, nil)
		}
		return r, true
	}
	if name == "size" || name == "count" && blk == nil && len(args) == 0 {
		return int64(len(items)), true
	}
	return in.arrayMethod(&rbArray{v: items}, name, args, blk, line)
}

// --- Array --------------------------------------------------------------------

func (in *rbInterp) arrayMethod(a *rbArray, name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	yield := func(v rbValue) rbValue {
		in.tick(line)
		return in.callProc(blk, []rbValue{v}, nil)
	}
	mutate := func() {
		if a.frozen {
			in.raise("FrozenError", line, "can't modify frozen Array: %s", rbInspect(a))
		}
	}
	needBlock := func() bool {
		if blk == nil {
			in.gap(line, "an enumerator from Array#"+name)
			return false
		}
		return true
	}
	// Homebrew's Array#second .. #fifth
	if k := map[string]int{"second": 1, "third": 2, "fourth": 3, "fifth": 4}[name]; k > 0 && len(args) == 0 {
		if k < len(a.v) {
			return a.v[k], true
		}
		return nil, true
	}
	if blk == nil && enumMethods[name] && !(name == "find_index" && len(args) > 0) &&
		!((name == "each_slice" || name == "each_cons") && len(args) == 0) {
		return &rbEnum{base: a, method: name, args: args}, true
	}
	n := int64(len(a.v))
	switch name {
	case "each":
		if !needBlock() {
			return &rbUnknown{}, true
		}
		for _, v := range append([]rbValue(nil), a.v...) {
			yield(v)
		}
		return a, true
	case "each_with_index", "each_with_object", "map_with_index", "each_index":
		if !needBlock() {
			return &rbUnknown{}, true
		}
		var memo rbValue
		if name == "each_with_object" {
			memo = args[0]
		}
		out := &rbArray{}
		for i, v := range append([]rbValue(nil), a.v...) {
			in.tick(line)
			switch name {
			case "each_with_object":
				in.callProc(blk, []rbValue{v, memo}, nil)
			case "each_index":
				in.callProc(blk, []rbValue{int64(i)}, nil)
			default:
				out.v = append(out.v, in.callProc(blk, []rbValue{v, int64(i)}, nil))
			}
		}
		switch name {
		case "each_with_object":
			return memo, true
		case "map_with_index":
			return out, true
		}
		return a, true
	case "reverse_each":
		if !needBlock() {
			return &rbUnknown{}, true
		}
		for i := len(a.v) - 1; i >= 0; i-- {
			yield(a.v[i])
		}
		return a, true
	case "map", "collect", "flat_map", "collect_concat", "filter_map":
		if !needBlock() {
			return &rbUnknown{}, true
		}
		out := &rbArray{}
		for _, v := range a.v {
			r := yield(v)
			switch {
			case name == "flat_map" || name == "collect_concat":
				if ra, ok := r.(*rbArray); ok {
					out.v = append(out.v, ra.v...)
				} else {
					out.v = append(out.v, r)
				}
			case name == "filter_map":
				if truthy(r) {
					out.v = append(out.v, r)
				}
			default:
				out.v = append(out.v, r)
			}
		}
		return out, true
	case "map!", "collect!":
		mutate()
		if !needBlock() {
			return &rbUnknown{}, true
		}
		for i, v := range a.v {
			a.v[i] = yield(v)
		}
		return a, true
	case "select", "filter", "reject", "select!", "filter!", "reject!", "keep_if", "delete_if":
		if !needBlock() {
			return &rbUnknown{}, true
		}
		keep := name == "select" || name == "filter" || name == "select!" || name == "filter!" || name == "keep_if"
		out := &rbArray{}
		for _, v := range a.v {
			r := yield(v)
			if _, ok := r.(*rbUnknown); ok {
				in.gap(line, "a filter condition")
			}
			if truthy(r) == keep {
				out.v = append(out.v, v)
			}
		}
		if strings.HasSuffix(name, "!") || name == "keep_if" || name == "delete_if" {
			mutate()
			a.v = out.v
			return a, true
		}
		return out, true
	case "grep", "grep_v":
		if len(args) != 1 {
			in.raise("ArgumentError", line, "wrong number of arguments (given %d, expected 1)", len(args))
		}
		out := &rbArray{}
		for _, v := range a.v {
			if in.caseEq(args[0], v, line) == (name == "grep") {
				if blk != nil {
					v = in.callProc(blk, []rbValue{v}, nil)
				}
				out.v = append(out.v, v)
			}
		}
		return out, true
	case "partition":
		if !needBlock() {
			return &rbUnknown{}, true
		}
		yes, no := &rbArray{}, &rbArray{}
		for _, v := range a.v {
			if truthy(yield(v)) {
				yes.v = append(yes.v, v)
			} else {
				no.v = append(no.v, v)
			}
		}
		return &rbArray{v: []rbValue{yes, no}}, true
	case "group_by":
		if !needBlock() {
			return &rbUnknown{}, true
		}
		h := newHash()
		for _, v := range a.v {
			k := yield(v)
			cur, _ := h.get(k)
			ca, ok := cur.(*rbArray)
			if !ok {
				ca = &rbArray{}
				h.set(k, ca)
			}
			ca.v = append(ca.v, v)
		}
		return h, true
	case "find", "detect":
		if !needBlock() {
			return &rbUnknown{}, true
		}
		for _, v := range a.v {
			if truthy(yield(v)) {
				return v, true
			}
		}
		return nil, true
	case "find_index", "index":
		for i, v := range a.v {
			if (blk != nil && truthy(yield(v))) || (blk == nil && len(args) > 0 && rbEq(v, args[0])) {
				return int64(i), true
			}
		}
		return nil, true
	case "any?", "all?", "none?", "one?", "count":
		cnt := 0
		for _, v := range a.v {
			var hit bool
			switch {
			case blk != nil:
				hit = truthy(yield(v))
			case len(args) > 0:
				hit = truthy(in.caseEq(args[0], v, line))
				if name == "count" {
					hit = rbEq(args[0], v)
				}
			case name == "count":
				hit = true
			default:
				hit = truthy(v)
			}
			if hit {
				cnt++
			}
		}
		switch name {
		case "any?":
			return cnt > 0, true
		case "all?":
			return cnt == len(a.v), true
		case "none?":
			return cnt == 0, true
		case "one?":
			return cnt == 1, true
		}
		return int64(cnt), true
	case "include?", "member?":
		for _, v := range a.v {
			if u, ok := args[0].(*rbUnknown); ok {
				return u, true
			}
			if rbEq(v, args[0]) {
				return true, true
			}
		}
		return false, true
	case "empty?":
		return n == 0, true
	case "length", "size":
		return n, true
	case "first", "last":
		if len(args) == 0 {
			if n == 0 {
				return nil, true
			}
			if name == "first" {
				return a.v[0], true
			}
			return a.v[n-1], true
		}
		k := min(toInt(args[0]), n)
		if name == "first" {
			return &rbArray{v: append([]rbValue(nil), a.v[:k]...)}, true
		}
		return &rbArray{v: append([]rbValue(nil), a.v[n-k:]...)}, true
	case "take":
		k := min(max(toInt(args[0]), 0), n)
		return &rbArray{v: append([]rbValue(nil), a.v[:k]...)}, true
	case "drop":
		k := min(max(toInt(args[0]), 0), n)
		return &rbArray{v: append([]rbValue(nil), a.v[k:]...)}, true
	case "[]", "slice", "at", "dig":
		if name == "dig" {
			var cur rbValue = a
			for _, k := range args {
				if cur == nil {
					return nil, true
				}
				cur = in.call(cur, "[]", []rbValue{k}, nil, line)
			}
			return cur, true
		}
		return in.arrayIndex(a, args, line), true
	case "[]=":
		mutate()
		if len(args) == 2 {
			i := toInt(args[0])
			if i < 0 {
				i += n
			}
			if i < 0 {
				in.raise("IndexError", line, "index %d too small for array", toInt(args[0]))
			}
			for int64(len(a.v)) <= i {
				a.v = append(a.v, nil)
			}
			a.v[i] = args[1]
			return args[1], true
		}
		return nil, false
	case "fetch":
		i := toInt(args[0])
		if i < 0 {
			i += n
		}
		if i >= 0 && i < n {
			return a.v[i], true
		}
		if len(args) > 1 {
			return args[1], true
		}
		if blk != nil {
			return yield(args[0]), true
		}
		in.raise("IndexError", line, "index %d outside of array bounds", toInt(args[0]))
	case "<<", "push", "append":
		mutate()
		a.v = append(a.v, args...)
		return a, true
	case "unshift", "prepend":
		mutate()
		a.v = append(append([]rbValue(nil), args...), a.v...)
		return a, true
	case "pop", "shift":
		mutate()
		if n == 0 {
			return nil, true
		}
		if name == "pop" {
			v := a.v[n-1]
			a.v = a.v[:n-1]
			return v, true
		}
		v := a.v[0]
		a.v = a.v[1:]
		return v, true
	case "concat":
		mutate()
		for _, x := range args {
			a.v = append(a.v, toArray(x)...)
		}
		return a, true
	case "insert":
		mutate()
		i := int(toInt(args[0]))
		if i < 0 {
			i += len(a.v) + 1
		}
		if i < 0 || i > len(a.v) {
			return nil, false
		}
		a.v = append(a.v[:i], append(append([]rbValue(nil), args[1:]...), a.v[i:]...)...)
		return a, true
	case "delete":
		mutate()
		var out []rbValue
		var found rbValue
		for _, v := range a.v {
			if rbEq(v, args[0]) {
				found = v
				continue
			}
			out = append(out, v)
		}
		a.v = out
		return found, true
	case "delete_at":
		mutate()
		i := toInt(args[0])
		if i < 0 {
			i += n
		}
		if i < 0 || i >= n {
			return nil, true
		}
		v := a.v[i]
		a.v = append(a.v[:i], a.v[i+1:]...)
		return v, true
	case "clear":
		mutate()
		a.v = nil
		return a, true
	case "replace":
		mutate()
		a.v = toArray(args[0])
		return a, true
	case "+":
		o, ok := args[0].(*rbArray)
		if !ok {
			in.raise("TypeError", line, "no implicit conversion of %s into Array", className(args[0]))
		}
		return &rbArray{v: append(append([]rbValue(nil), a.v...), o.v...)}, true
	case "-", "difference":
		o := toArray(args[0])
		out := &rbArray{}
		for _, v := range a.v {
			if !containsVal(o, v) {
				out.v = append(out.v, v)
			}
		}
		return out, true
	case "&", "intersection":
		o := toArray(args[0])
		out := &rbArray{}
		for _, v := range a.v {
			if containsVal(o, v) && !containsVal(out.v, v) {
				out.v = append(out.v, v)
			}
		}
		return out, true
	case "|", "union":
		out := &rbArray{}
		for _, v := range append(append([]rbValue(nil), a.v...), toArray(args[0])...) {
			if !containsVal(out.v, v) {
				out.v = append(out.v, v)
			}
		}
		return out, true
	case "*":
		if s, ok := args[0].(string); ok {
			return in.arrayJoin(a, s), true
		}
		out := &rbArray{}
		for k := int64(0); k < toInt(args[0]); k++ {
			out.v = append(out.v, a.v...)
		}
		return out, true
	case "uniq", "uniq!":
		out := &rbArray{}
		var seen []rbValue
		for _, v := range a.v {
			key := v
			if blk != nil {
				key = yield(v)
			}
			if !containsVal(seen, key) {
				seen = append(seen, key)
				out.v = append(out.v, v)
			}
		}
		if name == "uniq!" {
			mutate()
			a.v = out.v
			return a, true
		}
		return out, true
	case "compact", "compact!":
		out := &rbArray{}
		for _, v := range a.v {
			if v != nil {
				out.v = append(out.v, v)
			}
		}
		if name == "compact!" {
			mutate()
			a.v = out.v
			return a, true
		}
		return out, true
	case "flatten", "flatten!":
		depth := int64(-1)
		if len(args) > 0 {
			depth = toInt(args[0])
		}
		out := &rbArray{v: flatten(a.v, depth)}
		if name == "flatten!" {
			mutate()
			a.v = out.v
			return a, true
		}
		return out, true
	case "reverse":
		out := &rbArray{}
		for i := len(a.v) - 1; i >= 0; i-- {
			out.v = append(out.v, a.v[i])
		}
		return out, true
	case "sort", "sort!":
		vs := append([]rbValue(nil), a.v...)
		if blk != nil {
			sort.SliceStable(vs, func(i, j int) bool { return toInt(in.callProc(blk, []rbValue{vs[i], vs[j]}, nil)) < 0 })
		} else {
			in.sortValues(vs, line)
		}
		if name == "sort!" {
			mutate()
			a.v = vs
			return a, true
		}
		return &rbArray{v: vs}, true
	case "sort_by", "min_by", "max_by":
		if !needBlock() {
			return &rbUnknown{}, true
		}
		type kv struct{ k, v rbValue }
		var items []kv
		for _, v := range a.v {
			items = append(items, kv{yield(v), v})
		}
		sort.SliceStable(items, func(i, j int) bool {
			c, ok := in.cmp(items[i].k, items[j].k)
			if !ok {
				in.raise("ArgumentError", line, "comparison failed")
			}
			return c < 0
		})
		switch name {
		case "min_by":
			if len(items) == 0 {
				return nil, true
			}
			return items[0].v, true
		case "max_by":
			if len(items) == 0 {
				return nil, true
			}
			return items[len(items)-1].v, true
		}
		out := &rbArray{}
		for _, it := range items {
			out.v = append(out.v, it.v)
		}
		return out, true
	case "min", "max":
		if n == 0 {
			return nil, true
		}
		vs := append([]rbValue(nil), a.v...)
		in.sortValues(vs, line)
		if name == "min" {
			return vs[0], true
		}
		return vs[len(vs)-1], true
	case "sum":
		var total rbValue = int64(0)
		if len(args) > 0 {
			total = args[0]
		}
		for _, v := range a.v {
			if blk != nil {
				v = yield(v)
			}
			total = in.call(total, "+", []rbValue{v}, nil, line)
		}
		return total, true
	case "inject", "reduce":
		var acc rbValue
		items := a.v
		var op string
		switch {
		case len(args) == 2:
			acc, op = args[0], in.toS(args[1])
		case len(args) == 1 && blk == nil:
			op = in.toS(args[0])
		case len(args) == 1:
			acc = args[0]
		}
		if acc == nil && len(args) != 2 && !(len(args) == 1 && blk != nil) {
			if len(items) == 0 {
				return nil, true
			}
			acc, items = items[0], items[1:]
		}
		for _, v := range items {
			if op != "" {
				acc = in.call(acc, op, []rbValue{v}, nil, line)
			} else {
				acc = in.callProc(blk, []rbValue{acc, v}, nil)
			}
		}
		return acc, true
	case "join":
		sep := ""
		if len(args) > 0 && args[0] != nil {
			sep = in.toS(args[0])
		}
		return in.arrayJoin(a, sep), true
	case "to_a", "entries", "to_ary":
		return a, true
	case "to_h":
		h := newHash()
		for _, v := range a.v {
			if blk != nil {
				v = yield(v)
			}
			pair, ok := v.(*rbArray)
			if !ok || len(pair.v) != 2 {
				in.raise("TypeError", line, "wrong element type %s (expected array)", className(v))
			}
			h.set(pair.v[0], pair.v[1])
		}
		return h, true
	case "zip":
		out := &rbArray{}
		for i, v := range a.v {
			row := &rbArray{v: []rbValue{v}}
			for _, o := range args {
				oa := toArray(o)
				if i < len(oa) {
					row.v = append(row.v, oa[i])
				} else {
					row.v = append(row.v, nil)
				}
			}
			out.v = append(out.v, row)
		}
		return out, true
	case "each_slice", "each_cons":
		k := int(toInt(args[0]))
		if k <= 0 {
			in.raise("ArgumentError", line, "invalid size")
		}
		out := &rbArray{}
		step := k
		if name == "each_cons" {
			step = 1
		}
		for i := 0; i < len(a.v); i += step {
			end := min(i+k, len(a.v))
			if name == "each_cons" && end-i < k {
				break
			}
			out.v = append(out.v, &rbArray{v: append([]rbValue(nil), a.v[i:end]...)})
		}
		if blk == nil {
			return out, true
		}
		for _, s := range out.v {
			yield(s)
		}
		return a, true
	case "tally":
		h := newHash()
		for _, v := range a.v {
			c, _ := h.get(v)
			h.set(v, toInt(c)+1)
		}
		return h, true
	case "sample", "shuffle":
		return nil, false
	case "inspect", "to_s":
		return rbInspect(a), true
	case "==", "eql?":
		return rbEq(a, args[0]), true
	case "hash":
		return int64(len(rbInspect(a))), true
	case "pack":
		return nil, false
	case "assoc":
		for _, v := range a.v {
			if p, ok := v.(*rbArray); ok && len(p.v) > 0 && rbEq(p.v[0], args[0]) {
				return p, true
			}
		}
		return nil, true
	case "values_at":
		out := &rbArray{}
		for _, k := range args {
			out.v = append(out.v, in.arrayIndex(a, []rbValue{k}, line))
		}
		return out, true
	case "rotate":
		if n == 0 {
			return &rbArray{}, true
		}
		k := int64(1)
		if len(args) > 0 {
			k = toInt(args[0])
		}
		k = ((k % n) + n) % n
		return &rbArray{v: append(append([]rbValue(nil), a.v[k:]...), a.v[:k]...)}, true
	case "cycle", "lazy", "each_entry", "step":
		return nil, false
	case "blank?":
		return n == 0, true
	case "present?":
		return n > 0, true
	}
	return nil, false
}

func containsVal(xs []rbValue, v rbValue) bool {
	for _, x := range xs {
		if rbEq(x, v) {
			return true
		}
	}
	return false
}

func flatten(xs []rbValue, depth int64) []rbValue {
	var out []rbValue
	for _, x := range xs {
		if a, ok := x.(*rbArray); ok && depth != 0 {
			out = append(out, flatten(a.v, depth-1)...)
			continue
		}
		out = append(out, x)
	}
	return out
}

func (in *rbInterp) arrayJoin(a *rbArray, sep string) string {
	parts := make([]string, 0, len(a.v))
	for _, v := range a.v {
		if sub, ok := v.(*rbArray); ok {
			parts = append(parts, in.arrayJoin(sub, sep))
			continue
		}
		parts = append(parts, in.toS(v))
	}
	return strings.Join(parts, sep)
}

func (in *rbInterp) arrayIndex(a *rbArray, args []rbValue, line int) rbValue {
	n := int64(len(a.v))
	if len(args) == 0 {
		in.raise("ArgumentError", line, "wrong number of arguments")
	}
	switch k := args[0].(type) {
	case int64:
		if len(args) == 2 {
			start, l := k, toInt(args[1])
			if start < 0 {
				start += n
			}
			if start < 0 || start > n || l < 0 {
				return nil
			}
			return &rbArray{v: append([]rbValue(nil), a.v[start:min(start+l, n)]...)}
		}
		if k < 0 {
			k += n
		}
		if k < 0 || k >= n {
			return nil
		}
		return a.v[k]
	case *rbRange:
		lo, hi := int64(0), n-1
		if k.lo != nil {
			lo = toInt(k.lo)
			if lo < 0 {
				lo += n
			}
		}
		if k.hi != nil {
			hi = toInt(k.hi)
			if hi < 0 {
				hi += n
			}
			if k.excl {
				hi--
			}
		}
		if lo < 0 || lo > n {
			return nil
		}
		hi = min(hi, n-1)
		if hi < lo {
			return &rbArray{}
		}
		return &rbArray{v: append([]rbValue(nil), a.v[lo:hi+1]...)}
	case float64:
		return in.arrayIndex(a, []rbValue{int64(k)}, line)
	}
	in.raise("TypeError", line, "no implicit conversion of %s into Integer", className(args[0]))
	return nil
}

// --- Hash ---------------------------------------------------------------------

func (in *rbInterp) hashMethod(h *rbHash, name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	pairs := func() []*rbArray {
		out := make([]*rbArray, len(h.keys))
		for i, k := range h.keys {
			out[i] = &rbArray{v: []rbValue{k, h.vals[i]}}
		}
		return out
	}
	yield2 := func(k, v rbValue) rbValue {
		in.tick(line)
		return in.callProc(blk, []rbValue{&rbArray{v: []rbValue{k, v}}}, nil)
	}
	if blk == nil && enumMethods[name] && name != "find_index" {
		pa := &rbArray{}
		for _, p := range pairs() {
			pa.v = append(pa.v, p)
		}
		return &rbEnum{base: pa, method: name, args: args}, true
	}
	switch name {
	case "shift":
		if len(h.keys) == 0 {
			return nil, true
		}
		k := h.keys[0]
		v, _ := h.del(k)
		return &rbArray{v: []rbValue{k, v}}, true
	case "[]":
		if v, ok := h.get(args[0]); ok {
			return v, true
		}
		return h.def, true
	case "[]=", "store":
		h.set(args[0], args[1])
		return args[1], true
	case "fetch":
		if v, ok := h.get(args[0]); ok {
			return v, true
		}
		if len(args) > 1 {
			return args[1], true
		}
		if blk != nil {
			return in.callProc(blk, []rbValue{args[0]}, nil), true
		}
		in.raise("KeyError", line, "key not found: %s", rbInspect(args[0]))
	case "dig":
		var cur rbValue = h
		for _, k := range args {
			if cur == nil {
				return nil, true
			}
			cur = in.call(cur, "[]", []rbValue{k}, nil, line)
		}
		return cur, true
	case "key?", "has_key?", "include?", "member?":
		_, ok := h.get(args[0])
		return ok, true
	case "value?", "has_value?":
		return containsVal(h.vals, args[0]), true
	case "key":
		for i, v := range h.vals {
			if rbEq(v, args[0]) {
				return h.keys[i], true
			}
		}
		return nil, true
	case "keys":
		return &rbArray{v: append([]rbValue(nil), h.keys...)}, true
	case "values":
		return &rbArray{v: append([]rbValue(nil), h.vals...)}, true
	case "values_at", "fetch_values":
		out := &rbArray{}
		for _, k := range args {
			v, ok := h.get(k)
			if !ok && name == "fetch_values" {
				in.raise("KeyError", line, "key not found: %s", rbInspect(k))
			}
			out.v = append(out.v, v)
		}
		return out, true
	case "length", "size", "count":
		if name == "count" && blk != nil {
			n := 0
			for i, k := range h.keys {
				if truthy(yield2(k, h.vals[i])) {
					n++
				}
			}
			return int64(n), true
		}
		return int64(len(h.keys)), true
	case "empty?":
		return len(h.keys) == 0, true
	case "each", "each_pair":
		if blk == nil {
			pairs := &rbArray{}
			for i, k := range h.keys {
				pairs.v = append(pairs.v, &rbArray{v: []rbValue{k, h.vals[i]}})
			}
			return &rbEnum{base: pairs, method: "each"}, true
		}
		keys, vals := append([]rbValue(nil), h.keys...), append([]rbValue(nil), h.vals...)
		for i := range keys {
			yield2(keys[i], vals[i])
		}
		return h, true
	case "each_key", "each_value":
		src := h.keys
		if name == "each_value" {
			src = h.vals
		}
		if blk == nil {
			return &rbEnum{base: &rbArray{v: append([]rbValue(nil), src...)}, method: "each"}, true
		}
		for _, v := range append([]rbValue(nil), src...) {
			in.callProc(blk, []rbValue{v}, nil)
		}
		return h, true
	case "select", "filter", "reject", "filter_map":
		if blk == nil {
			return in.gap(line, "an enumerator from Hash#"+name), true
		}
		if name == "filter_map" {
			out := &rbArray{}
			for i, k := range h.keys {
				if r := yield2(k, h.vals[i]); truthy(r) {
					out.v = append(out.v, r)
				}
			}
			return out, true
		}
		out := newHash()
		keep := name != "reject"
		for i, k := range h.keys {
			if truthy(yield2(k, h.vals[i])) == keep {
				out.set(k, h.vals[i])
			}
		}
		return out, true
	case "delete_if", "keep_if", "select!", "reject!", "filter!":
		keep := name == "keep_if" || name == "select!" || name == "filter!"
		out := newHash()
		for i, k := range h.keys {
			if truthy(yield2(k, h.vals[i])) == keep {
				out.set(k, h.vals[i])
			}
		}
		*h = *out
		return h, true
	case "transform_values", "transform_keys":
		out := newHash()
		for i, k := range h.keys {
			v := h.vals[i]
			if name == "transform_values" {
				out.set(k, in.callProc(blk, []rbValue{v}, nil))
			} else {
				out.set(in.callProc(blk, []rbValue{k}, nil), v)
			}
		}
		return out, true
	case "merge", "update", "merge!":
		target := h
		if name == "merge" {
			target = h.dup()
		}
		for _, a := range args {
			o, ok := a.(*rbHash)
			if !ok {
				in.raise("TypeError", line, "no implicit conversion of %s into Hash", className(a))
			}
			for i, k := range o.keys {
				if old, exists := target.get(k); exists && blk != nil {
					target.set(k, in.callProc(blk, []rbValue{k, old, o.vals[i]}, nil))
					continue
				}
				target.set(k, o.vals[i])
			}
		}
		return target, true
	case "delete":
		v, _ := h.del(args[0])
		return v, true
	case "slice":
		out := newHash()
		for _, k := range args {
			if v, ok := h.get(k); ok {
				out.set(k, v)
			}
		}
		return out, true
	case "except":
		out := h.dup()
		for _, k := range args {
			out.del(k)
		}
		return out, true
	case "compact":
		out := newHash()
		for i, k := range h.keys {
			if h.vals[i] != nil {
				out.set(k, h.vals[i])
			}
		}
		return out, true
	case "invert":
		out := newHash()
		for i, k := range h.keys {
			out.set(h.vals[i], k)
		}
		return out, true
	case "to_h", "to_hash":
		if blk != nil {
			out := newHash()
			for i, k := range h.keys {
				r := yield2(k, h.vals[i])
				if p, ok := r.(*rbArray); ok && len(p.v) == 2 {
					out.set(p.v[0], p.v[1])
				}
			}
			return out, true
		}
		return h, true
	case "to_a":
		out := &rbArray{}
		for _, p := range pairs() {
			out.v = append(out.v, p)
		}
		return out, true
	case "default":
		return h.def, true
	case "default=":
		h.def = args[0]
		return args[0], true
	case "inspect", "to_s":
		return rbInspect(h), true
	case "==", "eql?":
		return rbEq(h, args[0]), true
	case "clear":
		*h = *newHash()
		return h, true
	case "sort", "sort_by", "map", "collect", "flat_map", "each_with_object", "each_with_index",
		"any?", "all?", "none?", "find", "detect", "min_by", "max_by", "sum", "group_by",
		"partition", "first", "inject", "reduce", "include_pair?", "uniq", "zip", "tally", "find_all", "sum_by":
		var vs []rbValue
		for _, p := range pairs() {
			vs = append(vs, p)
		}
		if name == "find_all" {
			name = "select"
		}
		return in.arrayMethod(&rbArray{v: vs}, name, args, blk, line)
	case "blank?":
		return len(h.keys) == 0, true
	case "present?":
		return len(h.keys) > 0, true
	}
	return nil, false
}

// --- classes and modules ------------------------------------------------------

func (in *rbInterp) classMethod(c *rbClass, name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	// while a formula's code runs, formula_build.rb gives File, Dir and
	// friends their writing half (MisebrewFileOps.write, ...)
	if in.run != nil {
		if ops, ok := in.consts["Misebrew"+strings.ReplaceAll(c.name, "::", "")+"Ops"].(*rbUserClass); ok && ops.findSMethod(name) != nil {
			return in.callClass(ops, name, args, blk, line), true
		}
	}
	if c.name == "Math" {
		if v, ok := mathMethod(name, args); ok {
			return v, true
		}
	}
	switch {
	case c.name == "Struct" && name == "new":
		return in.structNew(args, blk, line), true
	case c.name == "Data" && name == "define":
		return in.dataDefine(args, blk, line), true
	case c.name == "JSON":
		if v, ok := in.jsonClassMethod(name, args, line); ok {
			return v, true
		}
	}
	arg := func(i int) string {
		if i >= len(args) {
			in.raise("ArgumentError", line, "wrong number of arguments (given %d, expected %d)", len(args), i+1)
		}
		if u, ok := args[i].(*rbUnknown); ok {
			panic(u)
		}
		return in.toS(args[i])
	}
	switch c.name {
	case "OS":
		switch name {
		case "mac?":
			return hostOS == "darwin", true
		case "linux?":
			return hostOS == "linux", true
		case "unsupported_configuration?":
			return false, true
		case "kernel_name":
			if hostOS == "darwin" {
				return "Darwin", true
			}
			return "Linux", true
		case "kernel_version":
			return &rbVersion{kernelVersion()}, true
		}
	case "OS::Mac", "MacOS":
		switch name {
		case "version":
			return &rbVersion{stripPatch(hostMacOSVersion())}, true
		case "full_version":
			return &rbVersion{hostMacOSVersion()}, true
		case "preferred_perl_version":
			// os/mac.rb: the system Perl that Sonoma and later ship
			major, _, _ := strings.Cut(hostMacOSVersion(), ".")
			if n, err := strconv.Atoi(major); err == nil && n >= 14 {
				return "5.34", true
			}
			return "5.30", true
		}
	case "Hardware", "Hardware::CPU":
		switch name {
		case "arm?":
			return hostArch == "arm64", true
		case "intel?":
			return hostArch == "amd64", true
		case "ppc?":
			return false, true
		case "arch":
			if hostArch == "arm64" {
				return rbSym("arm64"), true
			}
			return rbSym("x86_64"), true
		case "type":
			if hostArch == "arm64" {
				return rbSym("arm"), true
			}
			return rbSym("intel"), true
		case "cores":
			return int64(runtime.NumCPU()), true
		case "is_64_bit?", "64_bit?":
			return true, true
		case "is_32_bit?", "32_bit?":
			return false, true
		case "virtualized?", "in_rosetta2?":
			return false, true
		}
	case "ENV":
		return in.envMethod(name, args, blk, line)
	case "File":
		return in.fileMethod(name, args, blk, line)
	case "Dir":
		return in.dirMethod(name, args, blk, line)
	case "Socket":
		if name == "gethostname" {
			h, _ := os.Hostname()
			return h, true
		}
	case "Etc":
		switch name {
		case "getlogin":
			if u, err := user.Current(); err == nil {
				return u.Username, true
			}
			return nil, true
		case "nprocessors":
			return int64(runtime.NumCPU()), true
		}
	case "Process":
		switch name {
		case "pid":
			return int64(os.Getpid()), true
		case "uid", "euid":
			return int64(os.Getuid()), true
		}
	case "STDOUT", "STDERR":
		w := in.stdout
		if c.name == "STDERR" {
			w = in.stderr
		}
		switch name {
		case "puts":
			in.puts(w, args)
			return nil, true
		case "print", "write":
			for _, a := range args {
				fmt.Fprint(w, in.toS(a))
			}
			return nil, true
		case "flush", "sync", "sync=":
			return nil, true
		case "tty?", "isatty":
			return false, true
		}
	case "Gem":
		switch name {
		case "win_platform?":
			return false, true
		}
	case "Gem::Version":
		if name == "new" {
			return &rbVersion{arg(0)}, true
		}
	case "Shellwords":
		switch name {
		case "escape", "shellescape":
			return shellEscape(arg(0)), true
		case "split", "shellsplit":
			out := &rbArray{}
			for _, w := range strings.Fields(arg(0)) {
				out.v = append(out.v, w)
			}
			return out, true
		}
	case "Math":
		switch name {
		case "sqrt":
			return math.Sqrt(toFloat(args[0])), true
		}
	case "Regexp":
		switch name {
		case "new", "compile":
			return in.regexp(arg(0), "", line), true
		case "escape", "quote":
			return regexp.QuoteMeta(arg(0)), true
		case "union":
			var parts []string
			for _, a := range args {
				for _, x := range toArray(a) {
					if re, ok := x.(*rbRegexpV); ok {
						parts = append(parts, re.src)
					} else {
						parts = append(parts, regexp.QuoteMeta(in.toS(x)))
					}
				}
			}
			return in.regexp(strings.Join(parts, "|"), "", line), true
		}
	case "Array":
		if name == "new" {
			out := &rbArray{}
			if len(args) > 0 {
				for k := int64(0); k < toInt(args[0]); k++ {
					var v rbValue
					if len(args) > 1 {
						v = args[1]
					}
					if blk != nil {
						v = in.callProc(blk, []rbValue{k}, nil)
					}
					out.v = append(out.v, v)
				}
			}
			return out, true
		}
	case "Hash":
		if name == "new" {
			h := newHash()
			if len(args) > 0 {
				h.def = args[0]
			}
			return h, true
		}
	case "String":
		if name == "new" {
			if len(args) > 0 {
				return in.toS(args[0]), true
			}
			return "", true
		}
	case "Object":
		if name == "const_defined?" {
			n := arg(0)
			if _, ok := in.consts[n]; ok {
				return true, true
			}
			switch n {
			case "RUBY_PLATFORM", "RUBY_VERSION", "OS", "Hardware", "MacOS", "ENV", "File", "Dir",
				"Socket", "Etc", "RbConfig", "Process", "Gem":
				return true, true
			}
			if classNames[n] || errorIsA(n, "Exception") {
				return true, true
			}
			return in.gap(line, "Object.const_defined?("+rbInspect(n)+")"), true
		}
	case "Kernel":
		return in.callSelf(name, args, blk, line, newScope(nil, nil)), true
	case "Pathname":
		if name == "new" {
			return arg(0), true
		}
	}
	if name == "new" && errorIsA(c.name, "Exception") {
		msg := c.name
		if len(args) > 0 {
			msg = in.toS(args[0])
		}
		return &rbError{class: c.name, msg: msg, line: line}, true
	}
	switch name {
	case "name", "to_s", "inspect":
		return c.name, true
	case "===":
		return in.isA(args[0], c.name), true
	case "==":
		return rbEq(c, args[0]), true
	}
	return nil, false
}

func kernelVersion() string {
	out, err := exec.Command("uname", "-r").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (in *rbInterp) envMethod(name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	if v, ok := in.envExtra(name, args, blk, line); ok {
		return v, true
	}
	key := func() string {
		if len(args) == 0 {
			in.raise("ArgumentError", line, "wrong number of arguments (given 0, expected 1)")
		}
		if u, ok := args[0].(*rbUnknown); ok {
			panic(u)
		}
		s, ok := args[0].(string)
		if !ok {
			in.raise("TypeError", line, "no implicit conversion of %s into String", className(args[0]))
		}
		return s
	}
	switch name {
	case "[]":
		if v, ok := in.getenv(key()); ok {
			return v, true
		}
		return nil, true
	case "fetch":
		k := key()
		if v, ok := in.getenv(k); ok {
			return v, true
		}
		if len(args) > 1 {
			return args[1], true
		}
		if blk != nil {
			return in.callProc(blk, []rbValue{k}, nil), true
		}
		in.raise("KeyError", line, "key not found: %s", rbInspect(k))
	case "key?", "has_key?", "include?", "member?":
		_, ok := in.getenv(key())
		return ok, true
	case "[]=", "store":
		k := key()
		if len(args) < 2 || args[1] == nil {
			in.env[k] = nil
			return nil, true
		}
		v := in.toS(args[1])
		in.env[k] = &v
		return v, true
	case "delete":
		k := key()
		old, ok := in.getenv(k)
		in.env[k] = nil
		if ok {
			return old, true
		}
		return nil, true
	case "to_h", "to_hash", "keys", "values", "each", "each_pair", "select", "filter", "reject", "any?", "empty?", "map", "find", "count", "size", "length", "slice", "values_at", "sort":
		h := newHash()
		for _, kv := range in.environ() {
			if i := strings.IndexByte(kv, '='); i > 0 {
				h.set(kv[:i], kv[i+1:])
			}
		}
		if name == "to_h" || name == "to_hash" {
			return h, true
		}
		return in.hashMethod(h, name, args, blk, line)
	case "inspect", "to_s":
		return "ENV", true
	}
	return nil, false
}

func (in *rbInterp) path(v rbValue, line int) string {
	if u, ok := v.(*rbUnknown); ok {
		panic(u)
	}
	return in.resolve(in.toS(v))
}

func (in *rbInterp) expandTilde(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, ok := in.getenv("HOME")
		if !ok || home == "" {
			home, _ = os.UserHomeDir()
		}
		return home + p[1:]
	}
	if strings.HasPrefix(p, "~") {
		name := p[1:]
		rest := ""
		if i := strings.IndexByte(name, '/'); i >= 0 {
			name, rest = name[:i], name[i:]
		}
		if u, err := user.Lookup(name); err == nil {
			return u.HomeDir + rest
		}
	}
	return p
}

func (in *rbInterp) fileMethod(name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	arg := func(i int) rbValue {
		if i >= len(args) {
			in.raise("ArgumentError", line, "wrong number of arguments (given %d, expected %d)", len(args), i+1)
		}
		return args[i]
	}
	stat := func(follow bool) (os.FileInfo, error) {
		p := in.path(arg(0), line)
		if follow {
			return os.Stat(p)
		}
		return os.Lstat(p)
	}
	switch name {
	case "exist?", "exists?":
		_, err := stat(true)
		return err == nil, true
	case "file?":
		fi, err := stat(true)
		return err == nil && fi.Mode().IsRegular(), true
	case "directory?":
		fi, err := stat(true)
		return err == nil && fi.IsDir(), true
	case "symlink?":
		fi, err := stat(false)
		return err == nil && fi.Mode()&os.ModeSymlink != 0, true
	case "executable?":
		fi, err := stat(true)
		return err == nil && fi.Mode()&0o111 != 0, true
	case "readable?":
		f, err := os.Open(in.path(arg(0), line))
		if err == nil {
			f.Close()
		}
		return err == nil, true
	case "writable?":
		return false, false
	case "zero?", "empty?":
		fi, err := stat(true)
		return err == nil && fi.Size() == 0, true
	case "size?":
		fi, err := stat(true)
		if err != nil || fi.Size() == 0 {
			return nil, true
		}
		return fi.Size(), true
	case "size":
		fi, err := stat(true)
		if err != nil {
			in.raise("Errno::ENOENT", line, "No such file or directory @ rb_file_s_size - %s", in.toS(arg(0)))
		}
		return fi.Size(), true
	case "read", "readlines", "foreach":
		p := in.path(arg(0), line)
		data, err := os.ReadFile(p)
		if err != nil {
			in.raise("Errno::ENOENT", line, "No such file or directory @ rb_sysopen - %s", in.toS(arg(0)))
		}
		if name == "read" {
			return string(data), true
		}
		lines, _ := in.stringMethod(string(data), "lines", nil, nil, line)
		if name == "foreach" && blk != nil {
			for _, l := range lines.(*rbArray).v {
				in.callProc(blk, []rbValue{l}, nil)
			}
			return nil, true
		}
		if len(args) > 1 {
			if h, ok := args[len(args)-1].(*rbHash); ok {
				if chomp, _ := h.get(rbSym("chomp")); truthy(chomp) {
					for i, l := range lines.(*rbArray).v {
						lines.(*rbArray).v[i] = strings.TrimRight(l.(string), "\r\n")
					}
				}
			}
		}
		return lines, true
	case "join":
		var parts []string
		for _, a := range args {
			for _, x := range flatten([]rbValue{a}, -1) {
				parts = append(parts, in.toS(x))
			}
		}
		out := strings.Join(parts, "/")
		for strings.Contains(out, "//") {
			out = strings.ReplaceAll(out, "//", "/")
		}
		return out, true
	case "expand_path", "absolute_path":
		p := in.toS(arg(0))
		if name == "expand_path" && strings.HasPrefix(p, "~") {
			p = in.expandTilde(p)
		}
		if !filepath.IsAbs(p) {
			base := ""
			if len(args) > 1 && args[1] != nil {
				base = in.toS(args[1])
				if strings.HasPrefix(base, "~") {
					base = in.expandTilde(base)
				}
				if !filepath.IsAbs(base) {
					base = filepath.Join(in.workdir(), base)
				}
			} else {
				base = in.workdir()
			}
			p = filepath.Join(base, p)
		}
		return filepath.Clean(p), true
	case "realpath":
		p, err := filepath.EvalSymlinks(in.path(arg(0), line))
		if err != nil {
			in.raise("Errno::ENOENT", line, "No such file or directory @ realpath_rec - %s", in.toS(arg(0)))
		}
		return p, true
	case "readlink":
		p, err := os.Readlink(in.path(arg(0), line))
		if err != nil {
			in.raise("Errno::ENOENT", line, "No such file or directory @ rb_readlink - %s", in.toS(arg(0)))
		}
		return p, true
	case "basename":
		b := filepath.Base(in.toS(arg(0)))
		if len(args) > 1 {
			suf := in.toS(args[1])
			if suf == ".*" {
				b = strings.TrimSuffix(b, filepath.Ext(b))
			} else {
				b = strings.TrimSuffix(b, suf)
			}
		}
		return b, true
	case "dirname":
		return filepath.Dir(in.toS(arg(0))), true
	case "extname":
		b := filepath.Base(in.toS(arg(0)))
		if strings.HasPrefix(b, ".") && strings.Count(b, ".") == 1 {
			return "", true
		}
		return filepath.Ext(b), true
	case "split":
		p := in.toS(arg(0))
		return &rbArray{v: []rbValue{filepath.Dir(p), filepath.Base(p)}}, true
	}
	return nil, false
}

func (in *rbInterp) dirMethod(name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	switch name {
	case "exist?", "exists?":
		if len(args) == 0 {
			in.raise("ArgumentError", line, "wrong number of arguments")
		}
		fi, err := os.Stat(in.path(args[0], line))
		return err == nil && fi.IsDir(), true
	case "home":
		if len(args) > 0 {
			if u, err := user.Lookup(in.toS(args[0])); err == nil {
				return u.HomeDir, true
			}
			in.raise("ArgumentError", line, "user %s doesn't exist", in.toS(args[0]))
		}
		if v, ok := in.getenv("HOME"); ok && v != "" {
			return v, true
		}
		h, err := os.UserHomeDir()
		if err != nil {
			in.raise("ArgumentError", line, "couldn't find login name -- expanding '~'")
		}
		return h, true
	case "pwd", "getwd":
		return in.workdir(), true
	case "glob", "[]":
		out := &rbArray{}
		var pats []string
		for _, a := range args {
			if _, ok := a.(*rbHash); ok {
				continue
			}
			for _, x := range toArray(a) {
				pats = append(pats, in.toS(x))
			}
		}
		for _, pat := range pats {
			if strings.HasPrefix(pat, "~") {
				pat = in.expandTilde(pat)
			}
			matches := globStar(pat)
			sort.Strings(matches)
			for _, m := range matches {
				out.v = append(out.v, m)
			}
		}
		if blk != nil {
			for _, m := range out.v {
				in.callProc(blk, []rbValue{m}, nil)
			}
			return nil, true
		}
		return out, true
	case "children", "entries", "each_child", "empty?":
		if len(args) == 0 {
			in.raise("ArgumentError", line, "wrong number of arguments")
		}
		ents, err := os.ReadDir(in.path(args[0], line))
		if err != nil {
			in.raise("Errno::ENOENT", line, "No such file or directory @ dir_initialize - %s", in.toS(args[0]))
		}
		if name == "empty?" {
			return len(ents) == 0, true
		}
		out := &rbArray{}
		if name == "entries" {
			out.v = append(out.v, ".", "..")
		}
		for _, e := range ents {
			out.v = append(out.v, e.Name())
		}
		if name == "each_child" && blk != nil {
			for _, m := range out.v {
				in.callProc(blk, []rbValue{m}, nil)
			}
			return nil, true
		}
		return out, true
	}
	return nil, false
}

// globStar is filepath.Glob plus `**` (any number of directories) and
// `{a,b}` alternatives.
func globStar(pat string) []string {
	if i := strings.IndexByte(pat, '{'); i >= 0 {
		if j := strings.IndexByte(pat[i:], '}'); j > 0 {
			var out []string
			for _, alt := range strings.Split(pat[i+1:i+j], ",") {
				out = append(out, globStar(pat[:i]+alt+pat[i+j+1:])...)
			}
			return out
		}
	}
	if !strings.Contains(pat, "**") {
		m, _ := filepath.Glob(pat)
		return dropDotMatches(pat, m)
	}
	i := strings.Index(pat, "**")
	base := strings.TrimSuffix(pat[:i], "/")
	rest := strings.TrimPrefix(pat[i+2:], "/")
	if base == "" {
		base = "."
	}
	var out []string
	seen := map[string]bool{}
	_ = filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if p != base && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir // as Ruby, ** does not descend into dot directories
		}
		for _, m := range globStar(filepath.Join(p, rest)) {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
		return nil
	})
	return out
}

// dropDotMatches removes what Ruby's wildcards don't match: names starting
// with "." where the pattern's component doesn't start with one.
func dropDotMatches(pat string, matches []string) []string {
	pc := strings.Split(filepath.Clean(pat), "/")
	out := matches[:0]
	for _, m := range matches {
		if !dotMatch(pc, strings.Split(filepath.Clean(m), "/")) {
			out = append(out, m)
		}
	}
	return out
}

func dotMatch(pc, mc []string) bool {
	if len(mc) != len(pc) {
		return false
	}
	for i := range pc {
		if strings.ContainsAny(pc[i], "*?[") && !strings.HasPrefix(pc[i], ".") && strings.HasPrefix(mc[i], ".") {
			return true
		}
	}
	return false
}

// typeMethods are (some of) the methods builtin values respond to, for
// respond_to?.
var typeMethods = map[string]map[string]bool{
	"String": wordSet(`empty? length size to_s to_str to_sym to_i to_f upcase downcase capitalize strip chomp chop
		split lines each_line chars bytes include? start_with? end_with? sub gsub sub! gsub! match match? scan tr
		delete squeeze reverse + * % << =~ [] index rindex ljust rjust center count encoding force_encoding
		bytesize unpack unpack1 freeze frozen? dup succ next ord hex oct casecmp casecmp? empty? blank? present?`),
	"Array": wordSet(`empty? length size to_a to_ary each map select reject first last include? join flatten compact
		uniq sort sort_by push pop shift unshift << + - & | [] each_with_index any? all? none? find index sum min max
		group_by partition zip take drop count reverse concat delete dup freeze blank? present? to_h inject reduce`),
	"Hash": wordSet(`empty? length size to_h to_hash each each_pair map select reject keys values key? has_key?
		include? member? fetch dig merge merge! [] []= delete any? all? count find sort_by min_by max_by dup freeze
		transform_values transform_keys filter_map group_by blank? present? to_a each_with_object`),
	"Integer": wordSet(`to_i to_int to_s to_f + - * / % ** zero? positive? negative? times upto downto succ next
		abs even? odd? between? clamp floor ceil round`),
	"Symbol":   wordSet(`to_s to_sym to_proc length size empty? upcase downcase start_with? end_with? [] id2name name`),
	"NilClass": wordSet(`to_s to_a to_h to_i to_f nil? inspect`),
}

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

func typeResponds(v rbValue, name string) bool {
	switch v.(type) {
	case string:
		return typeMethods["String"][name]
	case *rbArray:
		return typeMethods["Array"][name]
	case *rbHash:
		return typeMethods["Hash"][name]
	case int64:
		return typeMethods["Integer"][name]
	case rbSym:
		return typeMethods["Symbol"][name]
	case nil:
		return typeMethods["NilClass"][name]
	}
	return false
}

// ctlThrow unwinds to the catch for its tag (Kernel#throw).
type ctlThrow struct {
	tag, v rbValue
}

// kernelControl is Kernel#catch, #throw, #caller and #at_exit for formula code.
func (in *rbInterp) kernelControl(name string, args []rbValue, blk *rbProc, line int) (result rbValue) {
	switch name {
	case "catch":
		var tag rbValue = &rbObject{"tag"}
		if len(args) > 0 {
			tag = args[0]
		}
		defer func() {
			if r := recover(); r != nil {
				if t, ok := r.(*ctlThrow); ok && (t.tag == tag || rbEq(t.tag, tag)) {
					result = t.v
					return
				}
				panic(r)
			}
		}()
		in.catchTags = append(in.catchTags, tag)
		defer func() { in.catchTags = in.catchTags[:len(in.catchTags)-1] }()
		return in.callProc(blk, []rbValue{tag}, nil)
	case "throw":
		if len(args) == 0 {
			in.raise("ArgumentError", line, "wrong number of arguments (given 0, expected 1..2)")
		}
		caught := false
		for _, t := range in.catchTags {
			if t == args[0] || rbEq(t, args[0]) {
				caught = true
			}
		}
		if !caught {
			in.raise("UncaughtThrowError", line, "uncaught throw %s", rbInspect(args[0]))
		}
		var v rbValue
		if len(args) > 1 {
			v = args[1]
		}
		panic(&ctlThrow{tag: args[0], v: v})
	case "caller":
		return &rbArray{}
	case "at_exit":
		if blk != nil {
			in.atExit = append(in.atExit, blk)
		}
		return blk
	}
	return nil
}
