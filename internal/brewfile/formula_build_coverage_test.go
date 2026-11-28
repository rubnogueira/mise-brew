package brewfile

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"unsafe"
)

// TestFormulaBuildCoverage checks, for every homebrew-core formula, that what
// its install, test and post_install code uses exists in mise-brew's build
// runtime (formula_build.rb, the prelude, the formula's own defs, or
// Kernel): each method it calls on itself, each constant, each method it
// calls on a constant (MacOS.sdk_path, ENV.cflags), on one of its paths
// (bin/"tool") or on another formula (Formula["name"]), as on Linux and as
// on macOS. It runs when MISEBREW_CORE_TAP is a homebrew-core checkout;
// MISEBREW_FORMULA_ONLY limits it to some formulae.
func TestFormulaBuildCoverage(t *testing.T) {
	tap := os.Getenv("MISEBREW_CORE_TAP")
	if tap == "" {
		t.Skip("MISEBREW_CORE_TAP is not set")
	}
	files, _ := filepath.Glob(filepath.Join(tap, "Formula", "*", "*.rb"))
	only := map[string]bool{}
	for _, n := range strings.Split(os.Getenv("MISEBREW_FORMULA_ONLY"), ",") {
		if n != "" {
			only[n] = true
		}
	}
	// each formula is checked as on Linux and as on macOS: what its code
	// needs only on one of them (inside `if OS.mac?`) exists there
	missing := map[string][]string{}
	defer func() { inspectFormulaRun = nil }()
	oldOS, oldArch, oldMac := hostOS, hostArch, macosVersionFn
	defer func() { hostOS, hostArch, macosVersionFn = oldOS, oldArch, oldMac }()
	checked := 0
	platforms := []struct{ os, arch, macos string }{{"linux", "amd64", ""}, {"darwin", "arm64", "15.1"}}
	missingOn := make([]map[string][]string, len(platforms))
	for pi, p := range platforms {
		hostOS, hostArch = p.os, p.arch
		macosVersionFn = func() string { return p.macos }
		missing := map[string][]string{}
		missingOn[pi] = missing
		for _, file := range files {
			name := strings.TrimSuffix(filepath.Base(file), ".rb")
			if len(only) > 0 && !only[name] {
				continue
			}
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			inspectFormulaRun = func(in *rbInterp, f rbValue) {
				checked++
				inst, ok := f.(*rbInstance)
				if !ok {
					return
				}
				seen := map[string]bool{}
				for _, m := range []string{"install", "test", "post_install", "fetch"} {
					meth := inst.cls.findIMethod(m)
					if meth == nil || meth.owner == nil || !strings.EqualFold(meth.owner.name, FormulaClassName(name)) {
						continue // the runtime's own, not the formula's
					}
					var body any = meth.def
					if meth.def == nil && meth.proc != nil {
						body = meth.proc.blk
					}
					sc := newScope(nil, &frame{name: m, self: f, cls: inst.cls, lex: []*rbUserClass{inst.cls}})
					walkConsts(body, func(x *nConst) {
						key := "constant " + constPath(x)
						if seen[key] {
							return
						}
						seen[key] = true
						ok := func() (ok bool) {
							defer func() {
								if recover() != nil {
									ok = false
								}
							}()
							_, unknown := in.eval(x, sc).(*rbUnknown)
							return !unknown
						}()
						if !ok {
							missing[key] = append(missing[key], name)
						}
					})
					walkConstCalls(body, func(x *nConst, call string) {
						if c := call[0]; !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_') {
							return // an operator (File::CREAT | File::WRONLY)
						}
						key := constPath(x) + "." + call
						if seen[key] {
							return
						}
						seen[key] = true
						ok := func() (ok bool) {
							defer func() {
								if recover() != nil {
									ok = false
								}
							}()
							recv := in.eval(x, sc)
							if _, unknown := recv.(*rbUnknown); unknown {
								return true // the constant itself is reported
							}
							return in.constResponds(recv, call)
						}()
						if !ok {
							missing[key] = append(missing[key], name)
						}
					})
					walkPathCalls(body, func(recv node, call, what string) {
						key := what + "." + call
						if seen[key] {
							return
						}
						seen[key] = true
						ok := func() (ok bool) {
							defer func() {
								if recover() != nil {
									ok = true // the receiver itself is unavailable here
								}
							}()
							v := in.eval(recv, sc)
							if v == nil {
								return true
							}
							if _, unknown := v.(*rbUnknown); unknown {
								return true
							}
							return truthy(in.call(v, "respond_to?", []rbValue{rbSym(call)}, nil, 0))
						}()
						if !ok {
							missing[key] = append(missing[key], name)
						}
					})
					locals := localNames(body)
					walkCalls(body, func(call string) {
						if seen[call] || locals[call] {
							return
						}
						seen[call] = true
						if in.userResponds(f, call) || in.methods[call] != nil || (kernelOnly[call] && !kernelGaps[call]) || hasReader(inst.cls, call) ||
							truthy(in.call(f, "respond_to?", []rbValue{rbSym(call)}, nil, 0)) {
							return
						}
						missing[call] = append(missing[call], name)
					})
				}
			}
			_, err = RunFormula(src, FormulaOptions{Name: name, Path: file, Prefix: "/opt/homebrew", Cellar: "/opt/homebrew/Cellar"},
				FormulaRun{Phase: "install"})
			if err != nil {
				t.Errorf("%s (%s): %v", name, p.os, err)
			}
		}
	}
	for key, fs := range missingOn[0] {
		on := map[string]bool{}
		for _, f := range missingOn[1][key] {
			on[f] = true
		}
		for _, f := range fs {
			if on[f] {
				missing[key] = append(missing[key], f)
			}
		}
	}
	checked /= len(platforms)
	names := make([]string, 0, len(missing))
	for n := range missing {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool { return len(missing[names[i]]) > len(missing[names[j]]) })
	for _, n := range names {
		fs := missing[n]
		t.Errorf("%-32s %4d formulae, e.g. %s", n, len(fs), strings.Join(fs[:min(4, len(fs))], " "))
	}
	t.Logf("%d formulae checked", checked)
}

// walkCalls calls fn with the name of every receiver-less method call in an
// AST (blocks included), skipping local variables.
func walkCalls(v any, fn func(string)) {
	callType := reflect.TypeOf(nCall{})
	seen := map[uintptr]bool{}
	var walk func(r reflect.Value)
	walk = func(r reflect.Value) {
		switch r.Kind() {
		case reflect.Pointer:
			if r.IsNil() || seen[r.Pointer()] {
				return
			}
			seen[r.Pointer()] = true
			walk(r.Elem())
		case reflect.Interface:
			if !r.IsNil() {
				walk(r.Elem())
			}
		case reflect.Struct:
			if r.Type() == callType {
				recv := r.FieldByName("recv")
				if recv.IsNil() && !r.FieldByName("local").Bool() {
					fn(r.FieldByName("name").String())
				}
			}
			for i := 0; i < r.NumField(); i++ {
				walk(r.Field(i))
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < r.Len(); i++ {
				walk(r.Index(i))
			}
		case reflect.Map:
			for _, k := range r.MapKeys() {
				walk(r.MapIndex(k))
			}
		}
	}
	walk(reflect.ValueOf(v))
}

// localNames are the variables an AST assigns or takes as parameters (a
// `key:` shorthand argument reads one without the parser marking it local).
func localNames(v any) map[string]bool {
	out := map[string]bool{}
	callType, paramsType := reflect.TypeOf(nCall{}), reflect.TypeOf(nParams{})
	assignType, multiType := reflect.TypeOf(nAssign{}), reflect.TypeOf(nMultiAssign{})
	targetName := func(t reflect.Value) {
		for t.Kind() == reflect.Interface || t.Kind() == reflect.Pointer {
			if t.IsNil() {
				return
			}
			t = t.Elem()
		}
		if t.Type() == callType && t.FieldByName("recv").IsNil() {
			out[t.FieldByName("name").String()] = true
		}
		if t.Type() == reflect.TypeOf(nSplat{}) {
			x := t.FieldByName("x")
			for x.Kind() == reflect.Interface || x.Kind() == reflect.Pointer {
				if x.IsNil() {
					return
				}
				x = x.Elem()
			}
			if x.Type() == callType {
				out[x.FieldByName("name").String()] = true
			}
		}
	}
	var walk func(r reflect.Value)
	seen := map[uintptr]bool{}
	walk = func(r reflect.Value) {
		switch r.Kind() {
		case reflect.Pointer:
			if r.IsNil() || seen[r.Pointer()] {
				return
			}
			seen[r.Pointer()] = true
			walk(r.Elem())
		case reflect.Interface:
			if !r.IsNil() {
				walk(r.Elem())
			}
		case reflect.Struct:
			switch r.Type() {
			case assignType:
				targetName(r.FieldByName("target"))
			case multiType:
				for i, l := 0, r.FieldByName("targets"); i < l.Len(); i++ {
					targetName(l.Index(i))
				}
			case callType:
				if r.FieldByName("local").Bool() {
					out[r.FieldByName("name").String()] = true
				}
			case paramsType:
				for _, f := range []string{"req", "post"} {
					for i, l := 0, r.FieldByName(f); i < l.Len(); i++ {
						out[l.Index(i).String()] = true
					}
				}
				for _, f := range []string{"opt", "kw"} {
					for i, l := 0, r.FieldByName(f); i < l.Len(); i++ {
						out[l.Index(i).FieldByName("name").String()] = true
					}
				}
				for _, f := range []string{"rest", "kwrest", "block"} {
					out[r.FieldByName(f).String()] = true
				}
			}
			for i := 0; i < r.NumField(); i++ {
				walk(r.Field(i))
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < r.Len(); i++ {
				walk(r.Index(i))
			}
		case reflect.Map:
			for _, k := range r.MapKeys() {
				walk(r.MapIndex(k))
			}
		}
	}
	walk(reflect.ValueOf(v))
	return out
}

// walkConstCalls calls fn for every method call on a constant (MacOS.sdk_path,
// Utils::Git.version, ENV.append_path) in an AST.
func walkConstCalls(v any, fn func(*nConst, string)) {
	callType := reflect.TypeOf(nCall{})
	seen := map[uintptr]bool{}
	var walk func(r reflect.Value)
	walk = func(r reflect.Value) {
		switch r.Kind() {
		case reflect.Pointer:
			if r.IsNil() || seen[r.Pointer()] {
				return
			}
			seen[r.Pointer()] = true
			walk(r.Elem())
		case reflect.Interface:
			if !r.IsNil() {
				walk(r.Elem())
			}
		case reflect.Struct:
			if r.Type() == callType {
				// the receiver, if it is a constant (unexported fields: through its pointer)
				if recv := r.FieldByName("recv"); !recv.IsNil() && recv.Elem().Type() == reflect.TypeOf(&nConst{}) {
					fn((*nConst)(unsafe.Pointer(recv.Elem().Pointer())), r.FieldByName("name").String())
				}
			}
			for i := 0; i < r.NumField(); i++ {
				walk(r.Field(i))
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < r.Len(); i++ {
				walk(r.Index(i))
			}
		case reflect.Map:
			for _, k := range r.MapKeys() {
				walk(r.MapIndex(k))
			}
		}
	}
	walk(reflect.ValueOf(v))
}

// kernelGaps are Kernel methods the interpreter knows but can't run.
var kernelGaps = map[string]bool{"binding": true}

// pathMethods are a formula's methods that return a Pathname.
var pathMethods = map[string]bool{
	"bin": true, "sbin": true, "lib": true, "libexec": true, "include": true, "share": true, "pkgshare": true,
	"prefix": true, "opt_prefix": true, "opt_bin": true, "opt_lib": true, "opt_include": true, "opt_share": true,
	"opt_libexec": true, "opt_pkgshare": true, "etc": true, "pkgetc": true, "var": true, "man": true, "doc": true,
	"info": true, "frameworks": true, "elisp": true, "bash_completion": true, "zsh_completion": true,
	"fish_completion": true, "zsh_function": true, "man1": true, "man2": true, "man3": true, "man5": true,
	"man7": true, "man8": true, "kext_prefix": true, "rack": true, "libexec_bin": false,
}

// walkPathCalls calls fn for every method call on a Pathname built from a
// formula's paths and string literals (bin/"tool", prefix.join("x")) or on
// another formula (Formula["name"]), with a label for the receiver's kind.
func walkPathCalls(v any, fn func(recv node, call, what string)) {
	var kind func(n node) string
	literal := func(n node) bool {
		s, ok := n.(*nStr)
		if !ok {
			return false
		}
		for _, p := range s.parts {
			if _, isStr := p.(string); !isStr {
				return false
			}
		}
		return true
	}
	kind = func(n node) string {
		c, ok := n.(*nCall)
		if !ok {
			return ""
		}
		switch {
		case c.recv == nil && len(c.args) == 0 && c.block == nil && !c.local && pathMethods[c.name]:
			return "Pathname"
		case (c.name == "/" || c.name == "+" || c.name == "join") && len(c.args) == 1 && literal(c.args[0]) && kind(c.recv) == "Pathname":
			return "Pathname"
		case c.name == "[]" && len(c.args) == 1 && literal(c.args[0]):
			if k, ok := c.recv.(*nConst); ok && k.name == "Formula" && k.scope == nil {
				return "Formula[]"
			}
		}
		return ""
	}
	callType := reflect.TypeOf(nCall{})
	seen := map[uintptr]bool{}
	var walk func(r reflect.Value)
	walk = func(r reflect.Value) {
		switch r.Kind() {
		case reflect.Pointer:
			if r.IsNil() || seen[r.Pointer()] {
				return
			}
			seen[r.Pointer()] = true
			if r.Elem().Type() == callType {
				c := (*nCall)(unsafe.Pointer(r.Pointer()))
				if c.recv != nil {
					if k := kind(c.recv); k != "" {
						if ch := c.name[0]; ch >= 'a' && ch <= 'z' || ch == '_' {
							fn(c.recv, c.name, k)
						}
					}
				}
			}
			walk(r.Elem())
		case reflect.Interface:
			if !r.IsNil() {
				walk(r.Elem())
			}
		case reflect.Struct:
			for i := 0; i < r.NumField(); i++ {
				walk(r.Field(i))
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < r.Len(); i++ {
				walk(r.Index(i))
			}
		case reflect.Map:
			for _, k := range r.MapKeys() {
				walk(r.MapIndex(k))
			}
		}
	}
	walk(reflect.ValueOf(v))
}

// walkConsts calls fn for every constant reference in an AST.
func walkConsts(v any, fn func(*nConst)) {
	constType := reflect.TypeOf(nConst{})
	seen := map[uintptr]bool{}
	var walk func(r reflect.Value)
	walk = func(r reflect.Value) {
		switch r.Kind() {
		case reflect.Pointer:
			if r.IsNil() || seen[r.Pointer()] {
				return
			}
			seen[r.Pointer()] = true
			if r.Elem().Type() == constType {
				fn((*nConst)(r.UnsafePointer()))
				return
			}
			walk(r.Elem())
		case reflect.Interface:
			if !r.IsNil() {
				walk(r.Elem())
			}
		case reflect.Struct:
			for i := 0; i < r.NumField(); i++ {
				walk(r.Field(i))
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < r.Len(); i++ {
				walk(r.Index(i))
			}
		case reflect.Map:
			for _, k := range r.MapKeys() {
				walk(r.MapIndex(k))
			}
		}
	}
	walk(reflect.ValueOf(v))
}

func constPath(x *nConst) string {
	if c, ok := x.scope.(*nConst); ok {
		return constPath(c) + "::" + x.name
	}
	return x.name
}

func hasReader(c *rbUserClass, name string) bool {
	for _, k := range c.ancestors() {
		if k.readers[name] {
			return true
		}
	}
	return false
}

// constResponds reports whether a class or module (a formula_build.rb one,
// or a builtin such as ENV, File or MacOS) has a class method: a builtin's
// is tried with no arguments, where an unknown method is a gap or a
// NoMethodError and a known one fails on its arguments or works.
func (in *rbInterp) constResponds(recv rbValue, name string) (ok bool) {
	if c, isUser := recv.(*rbUserClass); isUser {
		if c.findSMethod(name) != nil || c.findSMethod("method_missing") != nil {
			return true
		}
		for k := c; k != nil; k = k.super {
			if k.sreaders[name] {
				return true
			}
		}
		return truthy(in.call(c, "respond_to?", []rbValue{rbSym(name)}, nil, 0))
	}
	defer func() {
		if r := recover(); r != nil {
			e, isErr := r.(*rbError)
			ok = !isErr || !(e.class == "NoMethodError" && strings.Contains(e.msg, "'"+name+"'"))
		}
	}()
	_, unknown := in.call(recv, name, nil, nil, 0).(*rbUnknown)
	return !unknown
}
