package brewfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// --- values -------------------------------------------------------------------

type rbValue = any

type (
	rbSym   string
	rbArray struct {
		v      []rbValue
		frozen bool
	}
	rbHash struct {
		keys  []rbValue
		vals  []rbValue
		index map[string]int
		def   rbValue
		kw    bool // built from keyword arguments at a call
	}
	rbRange struct {
		lo, hi rbValue
		excl   bool
	}
	rbProc struct {
		blk    *nBlock
		sc     *scope
		lambda bool
		native func(args []rbValue, blk *rbProc) rbValue
	}
	// rbClass is a class or module constant: String, OS, ENV, File, ...
	rbClass struct{ name string }
	// rbUnknown is the result of something outside the supported subset; it
	// is truthy (conditions assume true, as the line parser did) and any
	// method called on it returns it again.
	rbUnknown struct{ what string }
	rbObject  struct{ name string } // main
	rbError   struct {
		class  string
		msg    string
		line   int
		status int // SystemExit's
	}
	rbStatus struct{ code int }
	rbMatch  struct {
		groups []rbValue
		names  []string
	}
)

var rbMain = &rbObject{"main"}

func newHash() *rbHash { return &rbHash{index: map[string]int{}} }

func (h *rbHash) get(k rbValue) (rbValue, bool) {
	if i, ok := h.index[hashKey(k)]; ok {
		return h.vals[i], true
	}
	return nil, false
}

func (h *rbHash) set(k, v rbValue) {
	key := hashKey(k)
	if i, ok := h.index[key]; ok {
		h.vals[i] = v
		return
	}
	h.index[key] = len(h.keys)
	h.keys = append(h.keys, k)
	h.vals = append(h.vals, v)
}

func (h *rbHash) del(k rbValue) (rbValue, bool) {
	key := hashKey(k)
	i, ok := h.index[key]
	if !ok {
		return nil, false
	}
	v := h.vals[i]
	h.keys = append(h.keys[:i], h.keys[i+1:]...)
	h.vals = append(h.vals[:i], h.vals[i+1:]...)
	h.index = map[string]int{}
	for j, k := range h.keys {
		h.index[hashKey(k)] = j
	}
	return v, true
}

func (h *rbHash) dup() *rbHash {
	n := newHash()
	for i, k := range h.keys {
		n.set(k, h.vals[i])
	}
	n.def = h.def
	return n
}

func hashKey(v rbValue) string {
	switch x := v.(type) {
	case string:
		return "s" + x
	case rbSym:
		return "y" + string(x)
	}
	return "v" + rbInspect(v)
}

func truthy(v rbValue) bool {
	return v != nil && v != false
}

// --- control flow -------------------------------------------------------------

type (
	ctlNext  struct{ v rbValue }
	ctlBreak struct {
		v    rbValue
		proc *rbProc
	}
	ctlReturn struct {
		v     rbValue
		frame *frame
	}
)

type frame struct {
	block *rbProc
	name  string
	// for methods and bodies of Brewfile-defined classes (nil: main)
	self   rbValue
	cls    *rbUserClass   // where `def` defines methods
	lex    []*rbUserClass // lexical class nesting, for constants
	sclass bool           // class << self
	method *rbMethod      // the method running, for super
	args   []rbValue
}

type scope struct {
	vars   map[string]rbValue
	parent *scope
	frame  *frame
}

func newScope(parent *scope, f *frame) *scope {
	if f == nil && parent != nil {
		f = parent.frame
	}
	return &scope{vars: map[string]rbValue{}, parent: parent, frame: f}
}

func (s *scope) lookup(name string) (rbValue, bool) {
	for c := s; c != nil; c = c.parent {
		if v, ok := c.vars[name]; ok {
			return v, true
		}
	}
	return nil, false
}

func (s *scope) assign(name string, v rbValue) {
	for c := s; c != nil; c = c.parent {
		if _, ok := c.vars[name]; ok {
			c.vars[name] = v
			return
		}
	}
	s.vars[name] = v
}

// --- interpreter --------------------------------------------------------------

type rbInterp struct {
	display string // name used in warnings
	file    string // current file, for __FILE__ and __dir__
	entries []BrewfileEntry
	// the same entries and cask_args as Bundle::Dsl holds them (Ruby values)
	rubyEntries  []rubyEntry
	caskArgsRuby *rbHash
	userErrors   map[string]string // exception classes the Brewfile defined: parent
	patFail      string            // why the last pattern did not match
	// formulaVersion is set while a formula is evaluated: another
	// formula's version (Formula["ruby"].version), "" if unknown
	formulaVersion func(name string) string
	cwd            string            // the build's working directory ("" for Brewfiles)
	run            *FormulaRun       // set while a formula's install, post_install or test runs
	strictGaps     bool              // what the subset can't evaluate is an error, not a gap
	procs          map[int64]*mbProc // background processes formula code started
	ios            map[int64]*mbIO   // their pipe ends
	nextIO         int64
	lastPid        int64
	deadline       time.Time // Timeout.timeout's
	listeners      map[int64]net.Listener
	gil            *sync.Mutex // once formula code starts a thread (rb_thread.go)
	threads        []*rbThread
	curThread      *rbThread          // nil: the main thread
	xml            map[int64]*xmlNode // REXML documents (rb_stdlib.go)
	catchTags      []rbValue          // Kernel#catch's, innermost last
	atExit         []*rbProc          // Kernel#at_exit's, run when formula code finishes
	patKeyFail     bool
	incomplete     bool
	methods        map[string]*nDef
	consts         map[string]rbValue
	ivars          map[string]rbValue
	gvars          map[string]rbValue
	env            map[string]*string // ENV changes made by the Brewfile
	loaded         map[string]bool
	steps          int
	depth          int
	stdout         io.Writer
	stderr         io.Writer
	warned         map[string]bool
}

const (
	rbMaxSteps = 20_000_000
	rbMaxDepth = 400
)

func newInterp(display, file string) *rbInterp {
	return &rbInterp{
		display:      display,
		file:         file,
		caskArgsRuby: newHash(),
		userErrors:   map[string]string{},
		methods:      map[string]*nDef{},
		consts:       map[string]rbValue{},
		ivars:        map[string]rbValue{},
		gvars:        map[string]rbValue{},
		env:          map[string]*string{},
		loaded:       map[string]bool{},
		stdout:       os.Stdout,
		stderr:       os.Stderr,
		warned:       map[string]bool{},
	}
}

func (in *rbInterp) raise(class string, line int, format string, a ...any) {
	panic(&rbError{class: class, msg: fmt.Sprintf(format, a...), line: line})
}

// gap records something the subset can't evaluate: a warning (once per
// line and construct) and an incomplete result.
func (in *rbInterp) gap(line int, what string) rbValue {
	if in.strictGaps {
		// a formula's install/test code must not silently skip what it can't do
		in.raise("NotImplementedError", line, "mise-brew can't run %s", what)
	}
	in.incomplete = true
	key := fmt.Sprintf("%d:%s", line, what)
	if !in.warned[key] {
		in.warned[key] = true
		in.warnf(line, "can't evaluate %s without Ruby", what)
	}
	return &rbUnknown{what}
}

func (in *rbInterp) warnf(line int, format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	if line > 0 {
		fmt.Fprintf(in.stderr, "Warning: %s:%d: %s\n", in.display, line, msg)
	} else {
		fmt.Fprintf(in.stderr, "Warning: %s: %s\n", in.display, msg)
	}
}

func (in *rbInterp) tick(line int) {
	in.steps++
	if in.run != nil {
		// formula code runs as long as it needs; Timeout.timeout bounds it
		if in.steps&1023 == 0 {
			if !in.deadline.IsZero() && time.Now().After(in.deadline) {
				in.deadline = time.Time{}
				in.raise("Timeout::Error", line, "execution expired")
			}
			if in.curThread != nil && in.curThread.killed {
				panic(threadKilled{})
			}
			if in.steps&4095 == 0 {
				in.yieldThread()
			}
		}
		return
	}
	if in.steps > rbMaxSteps {
		in.raise("RuntimeError", line, "the Brewfile did not finish evaluating (endless loop?)")
	}
}

// waitLimit is how long a blocking operation may wait under Timeout.timeout
// (0: no limit).
func (in *rbInterp) waitLimit() time.Duration {
	if in.deadline.IsZero() {
		return 0
	}
	if d := time.Until(in.deadline); d > 0 {
		return d
	}
	return time.Nanosecond
}

func (in *rbInterp) expired(line int) {
	in.deadline = time.Time{}
	in.raise("Timeout::Error", line, "execution expired")
}

func (in *rbInterp) evalBody(body []node, sc *scope) rbValue {
	var v rbValue
	for _, n := range body {
		v = in.eval(n, sc)
	}
	return v
}

func (in *rbInterp) eval(n node, sc *scope) rbValue {
	in.tick(0)
	switch x := n.(type) {
	case nil:
		return nil
	case *nLit:
		return x.v
	case *nStr:
		return in.interp(x.parts, sc)
	case *nDSym:
		return rbSym(in.interp(x.parts, sc))
	case *nXStr:
		return in.backtick(in.interp(x.parts, sc), x.line)
	case *nRegex:
		return in.regexp(in.interp(x.parts, sc), x.flags, x.line)
	case *nArray:
		a := &rbArray{}
		for _, e := range x.elems {
			if sp, ok := e.(*nSplat); ok {
				a.v = append(a.v, toArray(in.eval(sp.x, sc))...)
				continue
			}
			a.v = append(a.v, in.eval(e, sc))
		}
		return a
	case *nHash:
		h := newHash()
		h.kw = x.bare
		for _, p := range x.pairs {
			if p.key == nil {
				if src, ok := in.eval(p.val, sc).(*rbHash); ok {
					for i, k := range src.keys {
						h.set(k, src.vals[i])
					}
				}
				continue
			}
			h.set(in.eval(p.key, sc), in.eval(p.val, sc))
		}
		return h
	case *nSplat:
		return &rbArray{v: toArray(in.eval(x.x, sc))}
	case *nSelf:
		return selfOf(sc)
	case *nFile:
		return in.file
	case *nLine:
		return int64(x.line)
	case *nIVar:
		return in.ivarsOf(sc)[x.name]
	case *nGVar:
		return in.gvar(x.name)
	case *nConst:
		return in.constant(x, sc)
	case *nTop:
		return &rbClass{"Object"}
	case *nSeq:
		return in.evalBody(x.body, sc)
	case *nAnd:
		l := in.eval(x.l, sc)
		if !truthy(l) {
			return l
		}
		return in.eval(x.r, sc)
	case *nOr:
		l := in.eval(x.l, sc)
		if truthy(l) {
			return l
		}
		return in.eval(x.r, sc)
	case *nNot:
		v := in.eval(x.x, sc)
		if u, ok := v.(*rbUnknown); ok {
			return u
		}
		return !truthy(v)
	case *nIf:
		c := in.eval(x.cond, sc)
		if truthy(c) {
			return in.evalBody(x.then, sc)
		}
		return in.evalBody(x.els, sc)
	case *nWhile:
		return in.evalWhile(x, sc)
	case *nFor:
		return in.evalFor(x, sc)
	case *nCase:
		return in.evalCase(x, sc)
	case *nRange:
		return &rbRange{in.eval(x.lo, sc), in.eval(x.hi, sc), x.excl}
	case *nAssign:
		return in.evalAssign(x, sc)
	case *nMultiAssign:
		v := in.eval(x.val, sc)
		vals := toArray(v)
		if _, ok := v.(*rbArray); !ok {
			vals = []rbValue{v}
		}
		for i, t := range x.targets {
			var e rbValue
			if i < len(vals) {
				e = vals[i]
			}
			in.assignTo(t, e, sc, x.line)
		}
		return v
	case *nDef:
		if !in.defineMethod(x, sc) {
			in.methods[x.name] = x
		}
		return rbSym(x.name)
	case *nClass:
		return in.evalClass(x, sc)
	case *nSuper:
		return in.evalSuper(x, sc)
	case *nCaseIn:
		return in.evalCaseIn(x, sc)
	case *nRetry:
		panic(&ctlRetry{})
	case *nReturn:
		panic(&ctlReturn{in.eval(x.v, sc), sc.frame})
	case *nNext:
		panic(&ctlNext{in.eval(x.v, sc)})
	case *nBreak:
		panic(&ctlBreak{v: in.eval(x.v, sc)})
	case *nYield:
		if sc.frame == nil || sc.frame.block == nil {
			in.raise("LocalJumpError", x.line, "no block given (yield)")
		}
		args, _ := in.evalArgs(x.args, sc)
		return in.callProc(sc.frame.block, args, nil)
	case *nBegin:
		return in.evalBegin(x, sc)
	case *nDefined:
		return in.defined(x.x, sc)
	case *nLambda:
		return &rbProc{blk: x.block, sc: sc, lambda: true}
	case *nCall:
		return in.evalCall(x, sc)
	case *nBlockPass:
		return in.eval(x.x, sc)
	}
	return in.gap(0, fmt.Sprintf("%T", n))
}

func (in *rbInterp) interp(parts []any, sc *scope) string {
	var b strings.Builder
	for _, p := range parts {
		switch x := p.(type) {
		case string:
			b.WriteString(x)
		case node:
			b.WriteString(in.toS(in.eval(x, sc)))
		}
	}
	return b.String()
}

func (in *rbInterp) gvar(name string) rbValue {
	switch name {
	case "$?":
		return in.gvars["$?"]
	case "$stdout":
		return &rbClass{"STDOUT"}
	case "$stderr":
		return &rbClass{"STDERR"}
	case "$0", "$PROGRAM_NAME":
		if v, ok := in.gvars["$0"]; ok {
			return v
		}
		return "brew"
	case "$PROCESS_ID", "$$":
		return int64(os.Getpid())
	case "$/", "$INPUT_RECORD_SEPARATOR", "$RS":
		if v, ok := in.gvars["$/"]; ok {
			return v
		}
		return "\n"
	case "$CHILD_STATUS":
		return in.gvars["$?"]
	}
	return in.gvars[name]
}

func (in *rbInterp) evalWhile(x *nWhile, sc *scope) (result rbValue) {
	brk := &rbProc{}
	defer func() {
		if r := recover(); r != nil {
			if b, ok := r.(*ctlBreak); ok && (b.proc == nil || b.proc == brk) {
				result = b.v
				return
			}
			panic(r)
		}
	}()
	first := x.doWhile
	for {
		in.tick(0)
		if !first {
			c := in.eval(x.cond, sc)
			if _, ok := c.(*rbUnknown); ok {
				in.gap(0, "a loop condition")
				return nil
			}
			if truthy(c) == x.until {
				return nil
			}
		}
		first = false
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(*ctlNext); ok {
						return
					}
					panic(r)
				}
			}()
			in.evalBody(x.body, sc)
		}()
	}
}

func (in *rbInterp) evalFor(x *nFor, sc *scope) (result rbValue) {
	iter := in.eval(x.iter, sc)
	defer func() {
		if r := recover(); r != nil {
			if b, ok := r.(*ctlBreak); ok && b.proc == nil {
				result = b.v
				return
			}
			panic(r)
		}
	}()
	items, ok := in.iterate(iter, x.line)
	if !ok {
		return iter
	}
	for _, it := range items {
		if len(x.vars) == 1 {
			sc.assign(x.vars[0], it)
		} else {
			vals := toArray(it)
			for i, v := range x.vars {
				var e rbValue
				if i < len(vals) {
					e = vals[i]
				}
				sc.assign(v, e)
			}
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(*ctlNext); ok {
						return
					}
					panic(r)
				}
			}()
			in.evalBody(x.body, sc)
		}()
	}
	return iter
}

func (in *rbInterp) evalCase(x *nCase, sc *scope) rbValue {
	var subj rbValue
	if x.subject != nil {
		subj = in.eval(x.subject, sc)
	}
	for _, w := range x.whens {
		for _, vn := range w.vals {
			var cands []rbValue
			if sp, ok := vn.(*nSplat); ok {
				cands = toArray(in.eval(sp.x, sc))
			} else {
				cands = []rbValue{in.eval(vn, sc)}
			}
			for _, v := range cands {
				var hit rbValue
				if x.subject == nil {
					hit = v
				} else {
					hit = in.caseEq(v, subj, 0)
				}
				if _, ok := hit.(*rbUnknown); ok {
					in.gap(0, "a `when` clause")
					return in.evalBody(w.body, sc)
				}
				if truthy(hit) {
					return in.evalBody(w.body, sc)
				}
			}
		}
	}
	return in.evalBody(x.els, sc)
}

// caseEq is pattern === value.
func (in *rbInterp) caseEq(pattern, v rbValue, line int) rbValue {
	switch p := pattern.(type) {
	case *rbUnknown:
		return p
	case *rbClass:
		return in.isA(v, p.name)
	case *rbRange:
		return in.rangeIncludes(p, v)
	case *rbRegexpV:
		s, ok := v.(string)
		if sy, isSym := v.(rbSym); isSym {
			s, ok = string(sy), true
		}
		return ok && p.re.MatchString(s)
	case *rbProc:
		return in.callProc(p, []rbValue{v}, nil)
	case *rbUserClass:
		return in.callClass(p, "===", []rbValue{v}, nil, line)
	case *rbInstance:
		return in.callInstance(p, "===", []rbValue{v}, nil, line)
	}
	if _, ok := v.(*rbUnknown); ok {
		return v
	}
	return rbEq(pattern, v)
}

func (in *rbInterp) evalBegin(x *nBegin, sc *scope) (result rbValue) {
	if x.ensure != nil {
		defer func() {
			r := recover()
			in.evalBody(x.ensure, sc)
			if r != nil {
				panic(r)
			}
		}()
	}
	if len(x.rescues) == 0 {
		v := in.evalBody(x.body, sc)
		if x.elseB != nil {
			v = in.evalBody(x.elseB, sc)
		}
		return v
	}
	var caught *rbError
	func() {
		defer func() {
			if r := recover(); r != nil {
				if e, ok := r.(*rbError); ok {
					caught = e
					return
				}
				panic(r)
			}
		}()
		result = in.evalBody(x.body, sc)
	}()
	if caught == nil {
		if x.elseB != nil {
			result = in.evalBody(x.elseB, sc)
		}
		return result
	}
	for _, r := range x.rescues {
		match := len(r.classes) == 0 && in.errorIsA(caught.class, "StandardError")
		for _, cn := range r.classes {
			cv := in.eval(cn, sc)
			classes := []rbValue{cv}
			if a, ok := cv.(*rbArray); ok {
				classes = a.v
			}
			for _, e := range classes {
				switch c := e.(type) {
				case *rbClass:
					match = match || in.errorIsA(caught.class, c.name)
				case *rbUserClass:
					match = match || in.errorIsA(caught.class, c.name)
				}
			}
		}
		if match {
			if r.varName != "" {
				sc.assign(r.varName, caught)
			}
			in.gvars["$!"] = caught
			v, again := in.rescueBody(r.body, sc)
			if again {
				return in.evalBegin(x, sc) // retry
			}
			return v
		}
	}
	panic(caught)
}

type ctlRetry struct{}

// rescueBody runs a rescue clause; again reports `retry`.
func (in *rbInterp) rescueBody(body []node, sc *scope) (v rbValue, again bool) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(*ctlRetry); ok {
				again = true
				return
			}
			panic(r)
		}
	}()
	return in.evalBody(body, sc), false
}

var errorParents = map[string]string{
	"StandardError": "Exception", "ScriptError": "Exception", "SystemExit": "Exception",
	"Interrupt": "SignalException", "SignalException": "Exception", "NotImplementedError": "ScriptError",
	"LoadError": "ScriptError", "SyntaxError": "ScriptError",
	"RuntimeError": "StandardError", "ArgumentError": "StandardError", "TypeError": "StandardError",
	"NameError": "StandardError", "NoMethodError": "NameError", "IndexError": "StandardError",
	"KeyError": "IndexError", "StopIteration": "IndexError", "RangeError": "StandardError",
	"ZeroDivisionError": "StandardError", "IOError": "StandardError", "EOFError": "IOError", "ThreadError": "StandardError",
	"UncaughtThrowError": "ArgumentError",
	"SystemCallError":    "StandardError", "LocalJumpError": "StandardError", "FrozenError": "RuntimeError",
	"RegexpError": "StandardError", "EncodingError": "StandardError", "FloatDomainError": "RangeError",
	"Errno::ENOENT": "SystemCallError", "Errno::EACCES": "SystemCallError", "Errno::EEXIST": "SystemCallError",
	"Errno::ENOTDIR": "SystemCallError", "Errno::EISDIR": "SystemCallError", "Errno::ESRCH": "SystemCallError",
	"Errno::EPERM": "SystemCallError", "Errno::ECHILD": "SystemCallError", "Errno::ECONNREFUSED": "SystemCallError",
	"Errno::EPIPE": "SystemCallError", "Errno::EIO": "SystemCallError", "Errno::ECONNRESET": "SystemCallError",
	"Errno::EADDRINUSE": "SystemCallError", "Errno::EHOSTUNREACH": "SystemCallError", "Errno::ETIMEDOUT": "SystemCallError",
	"Errno::EAGAIN":          "SystemCallError",
	"NoMatchingPatternError": "StandardError", "NoMatchingPatternKeyError": "NoMatchingPatternError",
	"JSON::JSONError": "StandardError", "JSON::ParserError": "JSON::JSONError", "JSON::GeneratorError": "JSON::JSONError",
}

func errorIsA(class, want string) bool {
	for c := class; c != ""; c = errorParents[c] {
		if c == want {
			return true
		}
	}
	return want == "Object" || want == "BasicObject"
}

func (in *rbInterp) defined(n node, sc *scope) rbValue {
	switch x := n.(type) {
	case *nCall:
		if x.recv == nil && !x.parens && x.block == nil {
			if _, ok := sc.lookup(x.name); ok {
				return "local-variable"
			}
		}
		if x.recv == nil {
			if in.methods[x.name] != nil || dslKinds[x.name] || x.name == "cask_args" || kernelMethods[x.name] {
				return "method"
			}
			return nil
		}
		return "method"
	case *nConst:
		if x.scope == nil {
			if _, ok := in.consts[x.name]; ok {
				return "expression"
			}
		}
		// a constant outside the model is reported as a gap by constant()
		if _, unknown := in.constant(x, sc).(*rbUnknown); unknown {
			return nil
		}
		return "expression"
	case *nIVar:
		if _, ok := in.ivarsOf(sc)[x.name]; ok {
			return "instance-variable"
		}
		return nil
	case *nGVar:
		if _, ok := in.gvars[x.name]; ok {
			return "global-variable"
		}
		return nil
	case *nSelf:
		return "self"
	case *nLit:
		return "expression"
	}
	return "expression"
}

func (in *rbInterp) evalAssign(x *nAssign, sc *scope) rbValue {
	if x.op == "=" {
		v := in.eval(x.val, sc)
		in.assignTo(x.target, v, sc, x.line)
		return v
	}
	cur := in.readTarget(x.target, sc)
	var v rbValue
	switch x.op {
	case "||=":
		if truthy(cur) {
			return cur
		}
		v = in.eval(x.val, sc)
	case "&&=":
		if !truthy(cur) {
			return cur
		}
		v = in.eval(x.val, sc)
	default:
		v = in.call(cur, strings.TrimSuffix(x.op, "="), []rbValue{in.eval(x.val, sc)}, nil, x.line)
	}
	in.assignTo(x.target, v, sc, x.line)
	return v
}

func (in *rbInterp) readTarget(t node, sc *scope) rbValue {
	if c, ok := t.(*nCall); ok && c.recv == nil {
		v, _ := sc.lookup(c.name)
		return v
	}
	return in.eval(t, sc)
}

func (in *rbInterp) assignTo(t node, v rbValue, sc *scope, line int) {
	switch x := t.(type) {
	case *nCall:
		if x.recv == nil {
			sc.assign(x.name, v)
			return
		}
		recv := in.eval(x.recv, sc)
		if x.name == "[]" {
			args, _ := in.evalArgs(x.args, sc)
			in.call(recv, "[]=", append(args, v), nil, line)
			return
		}
		in.call(recv, x.name+"=", []rbValue{v}, nil, line)
	case *nIVar:
		in.ivarsOf(sc)[x.name] = v
	case *nGVar:
		in.gvars[x.name] = v
	case *nConst:
		if x.scope != nil {
			if c, ok := in.eval(x.scope, sc).(*rbUserClass); ok {
				c.consts[x.name] = v
				return
			}
			in.gap(line, "assigning a namespaced constant")
			return
		}
		in.setConst(x.name, v, sc)
	}
}

// evalArgs evaluates call arguments, expanding splats; a block pass (&blk,
// &:sym) is returned separately.
func (in *rbInterp) evalArgs(args []node, sc *scope) ([]rbValue, *rbProc) {
	var out []rbValue
	var blk *rbProc
	for _, a := range args {
		switch x := a.(type) {
		case *nSplat:
			out = append(out, toArray(in.eval(x.x, sc))...)
		case *nBlockPass:
			v := in.eval(x.x, sc)
			switch b := v.(type) {
			case *rbProc:
				blk = b
			case rbSym:
				name := string(b)
				blk = &rbProc{native: func(args []rbValue, _ *rbProc) rbValue {
					if len(args) == 0 {
						in.raise("ArgumentError", 0, "no receiver given")
					}
					return in.call(args[0], name, args[1:], nil, 0)
				}}
			case nil:
			default:
				blk = &rbProc{native: func([]rbValue, *rbProc) rbValue { return in.gap(0, "a block argument") }}
			}
		case *nHash:
			v := in.eval(a, sc)
			// `f(**{})` passes no argument at all
			if h, ok := v.(*rbHash); ok && x.bare && len(h.keys) == 0 && hasDoubleSplatOnly(x) {
				continue
			}
			out = append(out, v)
		default:
			out = append(out, in.eval(a, sc))
		}
	}
	return out, blk
}

func hasDoubleSplatOnly(h *nHash) bool {
	for _, p := range h.pairs {
		if p.key != nil {
			return false
		}
	}
	return true
}

func (in *rbInterp) evalCall(x *nCall, sc *scope) rbValue {
	in.tick(x.line)
	if x.recv == nil {
		if !x.parens && len(x.args) == 0 && x.block == nil {
			if v, ok := sc.lookup(x.name); ok {
				return v
			}
			if x.local {
				// `a = 1 if false` still declares a, as nil
				return nil
			}
		}
		args, blk := in.evalArgs(x.args, sc)
		if x.block != nil {
			blk = &rbProc{blk: x.block, sc: sc}
		}
		return in.withBreak(blk, func() rbValue { return in.callSelf(x.name, args, blk, x.line, sc) })
	}
	recv := in.eval(x.recv, sc)
	if x.safeNav && recv == nil {
		return nil
	}
	args, blk := in.evalArgs(x.args, sc)
	if x.block != nil {
		blk = &rbProc{blk: x.block, sc: sc}
	}
	v := in.withBreak(blk, func() rbValue { return in.call(recv, x.name, args, blk, x.line) })
	// strings are immutable values here; `s << "x"` on a local variable
	// updates the variable the way Ruby's in-place append would be seen
	if x.name == "<<" || x.name == "concat" {
		if _, ok := recv.(string); ok {
			if c, ok := x.recv.(*nCall); ok && c.recv == nil && !c.parens && len(c.args) == 0 {
				if _, isVar := sc.lookup(c.name); isVar {
					sc.assign(c.name, v)
				}
			}
		}
	}
	return v
}

// withBreak runs a call whose block may `break` out of it.
func (in *rbInterp) withBreak(blk *rbProc, fn func() rbValue) (result rbValue) {
	if blk == nil || blk.blk == nil {
		return fn()
	}
	defer func() {
		if r := recover(); r != nil {
			if b, ok := r.(*ctlBreak); ok && (b.proc == blk || b.proc == nil) {
				result = b.v
				return
			}
			panic(r)
		}
	}()
	return fn()
}

// callProc calls a block or proc with Ruby's argument rules for blocks: a
// single array is spread over several parameters.
func (in *rbInterp) callProc(p *rbProc, args []rbValue, blk *rbProc) (result rbValue) {
	if p == nil {
		in.raise("LocalJumpError", 0, "no block given (yield)")
	}
	if p.native != nil {
		return p.native(args, blk)
	}
	in.depth++
	defer func() { in.depth-- }()
	if in.depth > rbMaxDepth {
		in.raise("SystemStackError", p.blk.line, "stack level too deep")
	}
	sc := newScope(p.sc, nil)
	ps := p.blk.params
	if ps != nil && !p.lambda && !ps.noSplat {
		n := len(ps.req) + len(ps.opt) + len(ps.post)
		if (n > 1 || (n == 1 && ps.hasRest)) && len(args) == 1 {
			if a, ok := args[0].(*rbArray); ok {
				args = a.v
			}
		}
	}
	in.bindParams(ps, args, blk, sc, false, p.blk.line)
	defer func() {
		if r := recover(); r != nil {
			switch c := r.(type) {
			case *ctlNext:
				result = c.v
				return
			case *ctlBreak:
				if c.proc == nil {
					c.proc = p
				}
				if p.lambda {
					result = c.v
					return
				}
			case *ctlReturn:
				if p.lambda {
					result = c.v
					return
				}
			}
			panic(r)
		}
	}()
	return in.evalBody(p.blk.body, sc)
}

func (in *rbInterp) bindParams(ps *nParams, args []rbValue, blk *rbProc, sc *scope, strict bool, line int) {
	if ps == nil {
		return
	}
	// keyword arguments come from a trailing hash passed as keywords
	// (`f(a: 1)`, `f(**h)`); a Hash passed positionally stays positional
	var kw *rbHash
	if len(ps.kw) > 0 || ps.kwrest != "" {
		if len(args) > 0 {
			if h, ok := args[len(args)-1].(*rbHash); ok && h.kw && (allSymKeys(h) || ps.kwrest != "") {
				kw = h
				args = args[:len(args)-1]
			}
		}
	}
	// keywords given to a positional parameter arrive as a plain Hash
	for j, a := range args {
		if h, ok := a.(*rbHash); ok && h.kw {
			args = append([]rbValue(nil), args...)
			args[j] = h.dup()
		}
	}
	need := len(ps.req) + len(ps.post)
	if strict && (len(args) < need || (!ps.hasRest && len(args) > need+len(ps.opt))) {
		in.raise("ArgumentError", line, "wrong number of arguments (given %d, expected %d)", len(args), need)
	}
	i := 0
	take := func() rbValue {
		if i < len(args) {
			v := args[i]
			i++
			return v
		}
		i++
		return nil
	}
	for _, n := range ps.req {
		sc.vars[n] = take()
	}
	optAvail := len(args) - need
	for _, o := range ps.opt {
		if optAvail > 0 && i < len(args) {
			sc.vars[o.name] = take()
			optAvail--
		} else {
			sc.vars[o.name] = in.eval(o.def, sc)
		}
	}
	if ps.hasRest {
		restN := len(args) - i - len(ps.post)
		rest := &rbArray{}
		for k := 0; k < restN; k++ {
			rest.v = append(rest.v, take())
		}
		if ps.rest != "" {
			sc.vars[ps.rest] = rest
		}
	}
	for _, n := range ps.post {
		sc.vars[n] = take()
	}
	// |(name, opts), i| takes an array argument apart
	for syn, d := range ps.destr {
		var vals []rbValue
		if a, ok := sc.vars[syn].(*rbArray); ok {
			vals = a.v
		} else {
			vals = []rbValue{sc.vars[syn]}
		}
		delete(sc.vars, syn)
		for j, n := range d.names {
			switch {
			case j == d.splat:
				end := len(vals) - (len(d.names) - j - 1)
				rest := &rbArray{}
				if j < end {
					rest.v = append(rest.v, vals[j:end]...)
				}
				sc.vars[n] = rest
			case d.splat >= 0 && j > d.splat:
				if k := len(vals) - (len(d.names) - j); k >= 0 && k < len(vals) {
					sc.vars[n] = vals[k]
				} else {
					sc.vars[n] = nil
				}
			case j < len(vals):
				sc.vars[n] = vals[j]
			default:
				sc.vars[n] = nil
			}
		}
	}
	used := map[string]bool{}
	for _, k := range ps.kw {
		used[k.name] = true
		if kw != nil {
			if v, ok := kw.get(rbSym(k.name)); ok {
				sc.vars[k.name] = v
				continue
			}
		}
		if k.def == nil {
			if strict {
				in.raise("ArgumentError", line, "missing keyword: :%s", k.name)
			}
			sc.vars[k.name] = nil
			continue
		}
		sc.vars[k.name] = in.eval(k.def, sc)
	}
	if ps.kwrest != "" {
		rest := newHash()
		if kw != nil {
			for j, k := range kw.keys {
				if s, ok := k.(rbSym); !ok || !used[string(s)] {
					rest.set(k, kw.vals[j])
				}
			}
		}
		sc.vars[ps.kwrest] = rest
	}
	if ps.block != "" {
		if blk != nil {
			sc.vars[ps.block] = blk
		} else {
			sc.vars[ps.block] = nil
		}
	}
}

func allSymKeys(h *rbHash) bool {
	for _, k := range h.keys {
		if _, ok := k.(rbSym); !ok {
			return false
		}
	}
	return len(h.keys) > 0
}

// callDef runs a method defined with `def`.
func (in *rbInterp) callDef(d *nDef, args []rbValue, blk *rbProc, line int) (result rbValue) {
	in.depth++
	defer func() { in.depth-- }()
	if in.depth > rbMaxDepth {
		in.raise("SystemStackError", line, "stack level too deep")
	}
	f := &frame{block: blk, name: d.name}
	sc := newScope(nil, f)
	in.bindParams(d.params, args, blk, sc, true, line)
	defer func() {
		if r := recover(); r != nil {
			if ret, ok := r.(*ctlReturn); ok && ret.frame == f {
				result = ret.v
				return
			}
			panic(r)
		}
	}()
	return in.evalBegin(d.body, sc)
}

// --- running a Brewfile -------------------------------------------------------

// evalSource parses and runs src in scope sc.
func (in *rbInterp) evalSource(src, file string, sc *scope) rbValue {
	body, err := parseRuby(src, 1)
	if err != nil {
		var se *rbSyntaxError
		if errors.As(err, &se) {
			panic(&rbParseGap{file: file, err: se})
		}
		panic(err)
	}
	saved := in.file
	in.file = file
	defer func() { in.file = saved }()
	return in.evalBody(body, sc)
}

// rbParseGap: source the parser doesn't understand (possibly valid Ruby).
type rbParseGap struct {
	file string
	err  *rbSyntaxError
}

// EvalBrewfile evaluates a Brewfile the way `brew bundle` does, without Ruby.
// incomplete reports that something was outside the supported Ruby subset
// (it was warned about), so the result must not drive destructive commands.
func EvalBrewfile(src []byte, path, display string) (entries []BrewfileEntry, caskArgs map[string]any, incomplete bool, err error) {
	in := newInterp(display, path)
	defer func() {
		if r := recover(); r != nil {
			switch e := r.(type) {
			case *rbError:
				where := ""
				if e.line > 0 {
					where = fmt.Sprintf(" (%s:%d)", display, e.line)
				}
				err = fmt.Errorf("Invalid Brewfile: %s%s", e.message(), where)
			case *rbParseGap:
				err = &UnsupportedSyntaxError{File: e.file, Line: e.err.line, Msg: e.err.msg}
			case *ctlReturn: // `return` at the top level ends the Brewfile
				entries, caskArgs, incomplete = in.entries, in.caskArgsMap(), in.incomplete
			case *ctlBreak, *ctlNext:
				err = fmt.Errorf("Invalid Brewfile: Invalid break/next")
			case *rbUnknown:
				entries, caskArgs, incomplete = in.entries, in.caskArgsMap(), true
			default:
				// a gap in the evaluator itself: fall back like for syntax
				// it can't parse, never crash `brew bundle`
				err = &UnsupportedSyntaxError{File: display, Msg: fmt.Sprintf("internal error: %v", r)}
			}
		}
	}()
	in.evalSource(string(src), path, newScope(nil, &frame{name: "<main>"}))
	return in.entries, in.caskArgsMap(), in.incomplete, nil
}

// UnsupportedSyntaxError: Ruby syntax outside the supported subset.
type UnsupportedSyntaxError struct {
	File string
	Line int
	Msg  string
}

func (e *UnsupportedSyntaxError) Error() string {
	return fmt.Sprintf("%s:%d: %s", e.File, e.Line, e.Msg)
}

func (e *rbError) message() string {
	if e.class == "RuntimeError" || e.class == "" {
		return e.msg
	}
	return fmt.Sprintf("%s (%s)", e.msg, e.class)
}

// --- shell commands -----------------------------------------------------------

func (in *rbInterp) environ() []string {
	env := os.Environ()
	if len(in.env) == 0 {
		return env
	}
	var out []string
	for _, kv := range env {
		k := kv[:max(strings.IndexByte(kv, '='), 0)]
		if _, changed := in.env[k]; !changed {
			out = append(out, kv)
		}
	}
	for k, v := range in.env {
		if v != nil {
			out = append(out, k+"="+*v)
		}
	}
	return out
}

func (in *rbInterp) getenv(k string) (string, bool) {
	if v, ok := in.env[k]; ok {
		if v == nil {
			return "", false
		}
		return *v, true
	}
	return os.LookupEnv(k)
}

func (in *rbInterp) command(args []rbValue, line int) *exec.Cmd {
	var cmd *exec.Cmd
	if len(args) == 1 {
		cmd = exec.Command("/bin/sh", "-c", in.toS(args[0]))
	} else {
		var ss []string
		for _, a := range args {
			ss = append(ss, in.toS(a))
		}
		cmd = exec.Command(ss[0], ss[1:]...)
	}
	cmd.Env = in.environ()
	if in.run != nil {
		if p := lookPathIn(cmd.Args[0], cmd.Env); p != "" {
			cmd.Path, cmd.Err = p, nil
		}
	}
	if in.cwd != "" {
		cmd.Dir = in.cwd
	} else if in.file != "" && in.file != "-" {
		cmd.Dir = filepath.Dir(in.file)
	}
	return cmd
}

func (in *rbInterp) backtick(cmdline string, line int) rbValue {
	cmd := in.command([]rbValue{cmdline}, line)
	cmd.Stderr = in.stderr
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	in.setStatus(cmd, err)
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		in.raise("Errno::ENOENT", line, "No such file or directory - %s", cmdline)
	}
	return out.String()
}

func (in *rbInterp) system(args []rbValue, line int) rbValue {
	if len(args) == 0 {
		in.raise("ArgumentError", line, "wrong number of arguments (given 0, expected 1+)")
	}
	cmd := in.command(args, line)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, in.stdout, in.stderr
	err := cmd.Run()
	in.setStatus(cmd, err)
	var ee *exec.ExitError
	switch {
	case err == nil:
		return true
	case errors.As(err, &ee):
		return false
	}
	return nil
}

func (in *rbInterp) setStatus(cmd *exec.Cmd, err error) {
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	} else if err != nil {
		code = 127
	}
	in.gvars["$?"] = &rbStatus{code}
	in.gvars["$CHILD_STATUS"] = in.gvars["$?"]
}

// --- conversions --------------------------------------------------------------

func toArray(v rbValue) []rbValue {
	switch x := v.(type) {
	case *rbArray:
		return append([]rbValue(nil), x.v...)
	case nil:
		return nil
	case *rbHash:
		var out []rbValue
		for i, k := range x.keys {
			out = append(out, &rbArray{v: []rbValue{k, x.vals[i]}})
		}
		return out
	case *rbRange:
		if items, ok := rangeItems(x); ok {
			return items
		}
	}
	return []rbValue{v}
}

func (in *rbInterp) toS(v rbValue) string {
	switch x := v.(type) {
	case *rbInstance:
		if m := x.cls.findIMethod("to_s"); m != nil {
			return in.toS(in.callMethod(m, x, nil, nil, 0))
		}
		return inspectInstance(x)
	case *rbUserClass:
		return x.name
	case nil:
		return ""
	case string:
		return x
	case rbSym:
		return string(x)
	case *rbArray:
		return rbInspect(x)
	case *rbError:
		return x.msg
	case *rbUnknown:
		return ""
	case *rbStatus:
		return fmt.Sprintf("pid 0 exit %d", x.code)
	case *rbMatch:
		if len(x.groups) > 0 {
			return in.toS(x.groups[0])
		}
		return ""
	case *rbVersion:
		return x.s
	}
	return rbInspect(v)
}

func rbInspect(v rbValue) string {
	switch x := v.(type) {
	case *rbInstance:
		return inspectInstance(x)
	case *rbUserClass:
		return x.name
	case nil:
		return "nil"
	case bool:
		if x {
			return "true"
		}
		return "false"
	case int64:
		return fmt.Sprint(x)
	case float64:
		return formatFloat(x)
	case string:
		return rubyQuote(x)
	case rbSym:
		if isPlainSym(string(x)) {
			return ":" + string(x)
		}
		return ":" + rubyQuote(string(x))
	case *rbArray:
		parts := make([]string, len(x.v))
		for i, e := range x.v {
			parts[i] = rbInspect(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *rbHash:
		if len(x.keys) == 0 {
			return "{}"
		}
		parts := make([]string, len(x.keys))
		for i, k := range x.keys {
			if s, ok := k.(rbSym); ok && isPlainSym(string(s)) {
				parts[i] = string(s) + ": " + rbInspect(x.vals[i])
			} else {
				parts[i] = rbInspect(k) + " => " + rbInspect(x.vals[i])
			}
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case *rbRange:
		op := ".."
		if x.excl {
			op = "..."
		}
		lo, hi := "", ""
		if x.lo != nil {
			lo = rbInspect(x.lo)
		}
		if x.hi != nil {
			hi = rbInspect(x.hi)
		}
		return lo + op + hi
	case *rbClass:
		return x.name
	case *rbObject:
		return x.name
	case *rbProc:
		if x.lambda {
			return "#<Proc (lambda)>"
		}
		return "#<Proc>"
	case *rbError:
		return fmt.Sprintf("#<%s: %s>", x.class, x.msg)
	case *rbUnknown:
		return "nil"
	case *rbRegexpV:
		return "/" + x.src + "/"
	case *rbStatus:
		return fmt.Sprintf("#<Process::Status: pid 0 exit %d>", x.code)
	case *rbVersion:
		return rubyQuote(x.s)
	case *rbMatch:
		return "#<MatchData>"
	}
	return fmt.Sprint(v)
}

func isPlainSym(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if !(isIdentChar(r) || (i == len(s)-1 && (r == '?' || r == '!' || r == '='))) {
			return false
		}
	}
	return isIdentStart([]rune(s)[0])
}

func rubyQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		case 0x1b:
			b.WriteString(`\e`)
		case '#':
			b.WriteRune(r)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\x%02X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func formatFloat(f float64) string {
	s := fmt.Sprintf("%g", f)
	if !strings.ContainsAny(s, ".eEn") {
		s += ".0"
	}
	return s
}

// jsonable converts a Ruby value into the options BrewfileEntry carries,
// the way the old Ruby shim's JSON did (symbols become strings).
func (in *rbInterp) jsonable(v rbValue, line int) any {
	switch x := v.(type) {
	case nil, bool, int64, float64, string:
		return x
	case rbSym:
		return string(x)
	case *rbArray:
		out := []any{}
		for _, e := range x.v {
			out = append(out, in.jsonable(e, line))
		}
		return out
	case *rbHash:
		out := map[string]any{}
		for i, k := range x.keys {
			out[in.toS(k)] = in.jsonable(x.vals[i], line)
		}
		return out
	case *rbUnknown:
		in.incomplete = true
		return nil
	}
	return in.toS(v)
}

// sortValues sorts with Ruby's <=>.
func (in *rbInterp) sortValues(vs []rbValue, line int) {
	sort.SliceStable(vs, func(i, j int) bool {
		c, ok := in.cmp(vs[i], vs[j])
		if !ok {
			in.raise("ArgumentError", line, "comparison of %s with %s failed", className(vs[i]), className(vs[j]))
		}
		return c < 0
	})
}
