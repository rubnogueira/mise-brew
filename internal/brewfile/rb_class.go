package brewfile

import (
	"fmt"
	"sort"
	"strings"
)

// Classes and modules a Brewfile defines: `class`/`module` bodies (reopened
// when they exist), `< Super`, `def` / `def self.` / `class << self`,
// `attr_*`, `include` / `extend self` / `module_function`, `define_method`,
// `super`, instance variables per object, constants per class, exception
// classes (raise/rescue), Comparable and Enumerable, and Struct.new.
// Inside a method of such a class `self` is that object, so the Brewfile DSL
// (brew, cask, ...) is not callable there, as in Ruby.

type (
	rbUserClass struct {
		name     string
		module   bool
		super    *rbUserClass
		builtin  string // a builtin superclass: an exception class or Struct
		consts   map[string]rbValue
		imethods map[string]*rbMethod
		smethods map[string]*rbMethod
		includes []*rbUserClass
		extends  []*rbUserClass
		mixins   map[string]bool // Comparable, Enumerable
		readers  map[string]bool
		writers  map[string]bool
		sreaders map[string]bool // attr_* in class << self
		swriters map[string]bool
		ivars    map[string]rbValue
		fields   []string // Struct members
		kwInit   bool
		modFunc  bool
	}
	rbMethod struct {
		def    *nDef
		proc   *rbProc // define_method
		owner  *rbUserClass
		lex    []*rbUserClass
		name   string
		single bool
	}
	rbInstance struct {
		cls    *rbUserClass
		ivars  map[string]rbValue
		frozen bool
	}
)

func newUserClass(name string, module bool) *rbUserClass {
	return &rbUserClass{
		name: name, module: module, consts: map[string]rbValue{}, imethods: map[string]*rbMethod{},
		smethods: map[string]*rbMethod{}, mixins: map[string]bool{}, readers: map[string]bool{},
		writers: map[string]bool{}, ivars: map[string]rbValue{}, sreaders: map[string]bool{},
		swriters: map[string]bool{},
	}
}

func (c *rbUserClass) isStruct() bool {
	for k := c; k != nil; k = k.super {
		if k.builtin == "Struct" {
			return true
		}
	}
	return false
}

func (c *rbUserClass) structFields() []string {
	for k := c; k != nil; k = k.super {
		if k.fields != nil {
			return k.fields
		}
	}
	return nil
}

// errorBase is the builtin exception class c descends from, if any.
func (c *rbUserClass) errorBase() string {
	for k := c; k != nil; k = k.super {
		if k.builtin != "" && k.builtin != "Struct" {
			return k.builtin
		}
	}
	return ""
}

// ancestors is Ruby's ancestor order: the class, its included modules (last
// included first), then its superclass's.
func (c *rbUserClass) ancestors() []*rbUserClass {
	var out []*rbUserClass
	seen := map[*rbUserClass]bool{}
	var add func(k *rbUserClass)
	add = func(k *rbUserClass) {
		if k == nil || seen[k] {
			return
		}
		seen[k] = true
		out = append(out, k)
		for i := len(k.includes) - 1; i >= 0; i-- {
			add(k.includes[i])
		}
	}
	for k := c; k != nil; k = k.super {
		add(k)
	}
	return out
}

func (c *rbUserClass) findIMethod(name string) *rbMethod {
	for _, k := range c.ancestors() {
		if m := k.imethods[name]; m != nil {
			return m
		}
	}
	return nil
}

func (c *rbUserClass) findSMethod(name string) *rbMethod {
	for k := c; k != nil; k = k.super {
		if m := k.smethods[name]; m != nil {
			return m
		}
		for i := len(k.extends) - 1; i >= 0; i-- {
			if m := k.extends[i].findIMethod(name); m != nil {
				return m
			}
		}
	}
	return nil
}

func (c *rbUserClass) hasMixin(name string) bool {
	for _, k := range c.ancestors() {
		if k.mixins[name] {
			return true
		}
	}
	return false
}

func (c *rbUserClass) isA(other *rbUserClass) bool {
	for _, k := range c.ancestors() {
		if k == other {
			return true
		}
	}
	return false
}

func (c *rbUserClass) lookupConst(name string) (rbValue, bool) {
	for _, k := range c.ancestors() {
		if v, ok := k.consts[name]; ok {
			return v, true
		}
	}
	return nil, false
}

func (c *rbUserClass) kindName() string {
	if c.module {
		return "module"
	}
	return "class"
}

// --- self, ivars, constants -------------------------------------------------

func selfOf(sc *scope) rbValue {
	if sc != nil && sc.frame != nil && sc.frame.self != nil {
		return sc.frame.self
	}
	return rbMain
}

func (in *rbInterp) ivarsOf(sc *scope) map[string]rbValue {
	switch s := selfOf(sc).(type) {
	case *rbInstance:
		return s.ivars
	case *rbUserClass:
		return s.ivars
	}
	return in.ivars
}

func lexOf(sc *scope) []*rbUserClass {
	if sc != nil && sc.frame != nil {
		return sc.frame.lex
	}
	return nil
}

// lexicalConst looks name up in the classes the code is nested in, then in
// their ancestors.
func (in *rbInterp) lexicalConst(name string, sc *scope) (rbValue, bool) {
	lex := lexOf(sc)
	for i := len(lex) - 1; i >= 0; i-- {
		if v, ok := lex[i].consts[name]; ok {
			return v, true
		}
	}
	if len(lex) > 0 {
		if v, ok := lex[len(lex)-1].lookupConst(name); ok {
			return v, true
		}
	}
	return nil, false
}

func (in *rbInterp) setConst(name string, v rbValue, sc *scope) {
	if c, ok := v.(*rbUserClass); ok && c.name == "" {
		c.name = name // Point = Struct.new(:x)
		if lex := lexOf(sc); len(lex) > 0 {
			c.name = lex[len(lex)-1].name + "::" + name
		}
	}
	if lex := lexOf(sc); len(lex) > 0 {
		lex[len(lex)-1].consts[name] = v
		return
	}
	in.consts[name] = v
}

// errorIsA is errorIsA with the exception classes the Brewfile defined.
func (in *rbInterp) errorIsA(class, want string) bool {
	for c := class; c != ""; {
		if c == want {
			return true
		}
		if p, ok := in.userErrors[c]; ok {
			c = p
			continue
		}
		return errorIsA(c, want)
	}
	return false
}

// --- class and module definitions -------------------------------------------

func (in *rbInterp) evalClass(x *nClass, sc *scope) rbValue {
	if x.sclass {
		cls, ok := in.eval(x.super, sc).(*rbUserClass)
		if !ok {
			return in.gap(x.line, "class << on something other than a Brewfile-defined class")
		}
		f := &frame{name: "singleton class", self: cls, cls: cls, lex: lexOf(sc), sclass: true}
		return in.evalBody(x.body, newScope(nil, f))
	}
	container := (*rbUserClass)(nil)
	if lex := lexOf(sc); len(lex) > 0 && !x.top {
		container = lex[len(lex)-1]
	}
	for _, part := range x.path[:len(x.path)-1] {
		var v rbValue
		var ok bool
		if container != nil {
			v, ok = container.lookupConst(part)
		} else if v, ok = in.lexicalConst(part, sc); !ok {
			v, ok = in.consts[part]
		}
		c, isClass := v.(*rbUserClass)
		if !ok || !isClass {
			return in.gap(x.line, fmt.Sprintf("%s %s", map[bool]string{true: "module", false: "class"}[x.module], strings.Join(x.path, "::")))
		}
		container = c
	}
	name := x.path[len(x.path)-1]
	var existing rbValue
	var found bool
	if container != nil {
		existing, found = container.consts[name]
	} else if existing, found = in.consts[name]; !found {
		if classNames[name] || errorIsA(name, "Exception") || name == "Struct" {
			return in.gap(x.line, "reopening the builtin "+name)
		}
	}
	cls, _ := existing.(*rbUserClass)
	if found && cls == nil {
		in.raise("TypeError", x.line, "%s is not a %s", name, map[bool]string{true: "module", false: "class"}[x.module])
	}
	if cls == nil {
		full := name
		if container != nil {
			full = container.name + "::" + name
		}
		cls = newUserClass(full, x.module)
		if x.super != nil {
			switch s := in.eval(x.super, sc).(type) {
			case *rbUserClass:
				if s.module {
					in.raise("TypeError", x.line, "superclass must be an instance of Class (given an instance of Module)")
				}
				cls.super = s
			case *rbClass:
				if s.name != "Object" {
					if !errorIsA(s.name, "Exception") {
						return in.gap(x.line, "a subclass of "+s.name)
					}
					cls.builtin = s.name
				}
			case *rbUnknown:
				return s
			default:
				in.raise("TypeError", x.line, "superclass must be an instance of Class (given an instance of %s)", className(s))
			}
		}
		if base := cls.errorBase(); base != "" {
			parent := base
			if cls.super != nil {
				parent = cls.super.name
			}
			in.userErrors[full] = parent
		}
		if container != nil {
			container.consts[name] = cls
		} else {
			in.consts[name] = cls
		}
		// Class#inherited runs before the body, as in Ruby
		if cls.super != nil {
			if m := cls.super.findSMethod("inherited"); m != nil {
				in.callMethod(m, cls.super, []rbValue{cls}, nil, x.line)
			}
		}
	} else if cls.module != x.module {
		in.raise("TypeError", x.line, "%s is not a %s", name, map[bool]string{true: "module", false: "class"}[x.module])
	}
	lex := append(append([]*rbUserClass{}, lexOf(sc)...), cls)
	f := &frame{name: "<" + cls.kindName() + ":" + name + ">", self: cls, cls: cls, lex: lex}
	return in.evalBody(x.body, newScope(nil, f))
}

// defineMethod records a `def` made inside a class body or method.
func (in *rbInterp) defineMethod(x *nDef, sc *scope) bool {
	f := sc.frame
	if f == nil || f.cls == nil {
		return false
	}
	m := &rbMethod{def: x, owner: f.cls, lex: f.lex, name: x.name}
	switch {
	case x.singleton || f.sclass:
		m.single = true
		f.cls.smethods[x.name] = m
	default:
		f.cls.imethods[x.name] = m
		if f.cls.modFunc {
			f.cls.smethods[x.name] = m
		}
	}
	return true
}

// callMethod runs a user-defined method with self.
func (in *rbInterp) callMethod(m *rbMethod, self rbValue, args []rbValue, blk *rbProc, line int) (result rbValue) {
	in.depth++
	defer func() { in.depth-- }()
	if in.depth > rbMaxDepth {
		in.raise("SystemStackError", line, "stack level too deep")
	}
	if m.proc != nil {
		return in.callProcWithSelf(m.proc, self, m, args, blk)
	}
	f := &frame{block: blk, name: m.name, self: self, cls: m.owner, lex: m.lex, method: m, args: args}
	sc := newScope(nil, f)
	in.bindParams(m.def.params, args, blk, sc, true, line)
	defer func() {
		if r := recover(); r != nil {
			if ret, ok := r.(*ctlReturn); ok && ret.frame == f {
				result = ret.v
				return
			}
			panic(r)
		}
	}()
	return in.evalBegin(m.def.body, sc)
}

// callProcWithSelf runs a define_method body as a method of self.
func (in *rbInterp) callProcWithSelf(p *rbProc, self rbValue, m *rbMethod, args []rbValue, blk *rbProc) (result rbValue) {
	f := &frame{block: blk, name: m.name, self: self, cls: m.owner, lex: m.lex, method: m, args: args}
	sc := newScope(p.sc, f)
	in.bindParams(p.blk.params, args, blk, sc, true, p.blk.line)
	defer func() {
		if r := recover(); r != nil {
			switch c := r.(type) {
			case *ctlNext:
				result = c.v
				return
			case *ctlReturn:
				if c.frame == f || c.frame == p.sc.frame {
					result = c.v
					return
				}
			}
			panic(r)
		}
	}()
	return in.evalBody(p.blk.body, sc)
}

func (in *rbInterp) evalSuper(x *nSuper, sc *scope) rbValue {
	f := sc.frame
	// a block's super is its method's; class_eval & co. only rebind self
	for f != nil && (f.method == nil || (f.method.def == nil && f.method.proc == nil)) && sc.parent != nil {
		sc = sc.parent
		f = sc.frame
	}
	if f == nil || f.method == nil {
		in.raise("RuntimeError", x.line, "super called outside of method")
	}
	m := f.method
	args := f.args
	var blk *rbProc
	if !x.implicit {
		args, blk = in.evalArgs(x.call.args, sc)
	}
	if x.call.block != nil {
		blk = &rbProc{blk: x.call.block, sc: sc}
	} else if blk == nil {
		blk = f.block
	}
	self := f.self
	var chain []*rbUserClass
	if m.single {
		for k := m.owner.super; k != nil; k = k.super {
			chain = append(chain, k)
		}
		for _, k := range chain {
			if sm := k.smethods[m.name]; sm != nil {
				return in.callMethod(sm, self, args, blk, x.line)
			}
		}
	} else {
		cls := m.owner
		if inst, ok := self.(*rbInstance); ok {
			cls = inst.cls
		}
		anc := cls.ancestors()
		for i, k := range anc {
			if k == m.owner {
				for _, next := range anc[i+1:] {
					if nm := next.imethods[m.name]; nm != nil {
						return in.callMethod(nm, self, args, blk, x.line)
					}
				}
				break
			}
		}
	}
	if m.name == "inherited" || m.name == "included" || m.name == "extended" {
		return nil // Class#inherited and friends do nothing
	}
	if m.name == "initialize" || m.name == "respond_to_missing?" || m.name == "method_missing" || m.name == "to_s" || m.name == "inspect" {
		if inst, ok := self.(*rbInstance); ok {
			switch m.name {
			case "initialize":
				if inst.cls.isStruct() {
					in.structInit(inst, args, x.line)
				}
				return nil
			case "method_missing":
				in.raise("NoMethodError", x.line, "undefined method '%s' for an instance of %s", in.toS(args[0]), inst.cls.name)
			case "respond_to_missing?":
				return false
			}
			return rbInspect(inst)
		}
	}
	return in.gap(x.line, "super into a builtin method ("+m.name+")")
}

// --- calls on classes and objects -------------------------------------------

// callUser handles calls whose receiver is a Brewfile-defined class or object.
func (in *rbInterp) callUser(recv rbValue, name string, args []rbValue, blk *rbProc, line int) (rbValue, bool) {
	switch x := recv.(type) {
	case *rbUserClass:
		return in.callClass(x, name, args, blk, line), true
	case *rbInstance:
		return in.callInstance(x, name, args, blk, line), true
	}
	return nil, false
}

func symArgs(in *rbInterp, args []rbValue) []string {
	var out []string
	for _, a := range args {
		switch v := a.(type) {
		case *rbArray:
			out = append(out, symArgs(in, v.v)...)
		default:
			out = append(out, in.toS(v))
		}
	}
	return out
}

func (in *rbInterp) callClass(c *rbUserClass, name string, args []rbValue, blk *rbProc, line int) rbValue {
	if m := c.findSMethod(name); m != nil {
		return in.callMethod(m, c, args, blk, line)
	}
	for k := c; k != nil; k = k.super {
		if k.sreaders[name] && len(args) == 0 {
			return c.ivars["@"+name]
		}
		if n, ok := strings.CutSuffix(name, "="); ok && k.swriters[n] && len(args) == 1 {
			c.ivars["@"+n] = args[0]
			return args[0]
		}
	}
	switch name {
	case "new":
		if c.module {
			break
		}
		if base := c.errorBase(); base != "" {
			if c.findIMethod("initialize") != nil || c.findIMethod("message") != nil {
				return in.gap(line, "an exception class with its own initialize or message")
			}
			msg := c.name
			if len(args) > 0 {
				msg = in.toS(args[0])
			}
			return &rbError{class: c.name, msg: msg, line: line}
		}
		inst := &rbInstance{cls: c, ivars: map[string]rbValue{}}
		if m := c.findIMethod("initialize"); m != nil {
			in.callMethod(m, inst, args, blk, line)
		} else if c.isStruct() {
			in.structInit(inst, args, line)
		} else if len(args) > 0 {
			in.raise("ArgumentError", line, "wrong number of arguments (given %d, expected 0)", len(args))
		}
		return inst
	case "name", "to_s", "inspect":
		if c.name == "" {
			return nil
		}
		return c.name
	case "class":
		if c.module {
			return &rbClass{"Module"}
		}
		return &rbClass{"Class"}
	case "superclass":
		if c.super != nil {
			return c.super
		}
		if c.builtin != "" {
			return &rbClass{c.builtin}
		}
		return &rbClass{"Object"}
	case "ancestors":
		var out []rbValue
		for _, k := range c.ancestors() {
			out = append(out, k)
		}
		return &rbArray{v: out}
	case "===":
		switch v := args[0].(type) {
		case *rbInstance:
			return v.cls.isA(c)
		case *rbError:
			return in.errorIsA(v.class, c.name)
		}
		return false
	case "==", "equal?", "eql?":
		return args[0] == rbValue(c)
	case "<", "<=":
		o, ok := args[0].(*rbUserClass)
		if !ok {
			return nil
		}
		return c.isA(o) && (name == "<=" || c != o)
	case "attr_reader", "attr_writer", "attr_accessor", "attr":
		for _, n := range symArgs(in, args) {
			if name != "attr_writer" {
				c.readers[n] = true
			}
			if name == "attr_writer" || name == "attr_accessor" {
				c.writers[n] = true
			}
		}
		return nil
	case "include", "extend", "prepend":
		for _, a := range args {
			switch m := a.(type) {
			case *rbUserClass:
				if name == "extend" {
					c.extends = append(c.extends, m)
				} else {
					c.includes = append(c.includes, m)
				}
			case *rbClass:
				if m.name == "Comparable" || m.name == "Enumerable" || m.name == "Kernel" {
					c.mixins[m.name] = true
					continue
				}
				return in.gap(line, name+" "+m.name)
			default:
				in.raise("TypeError", line, "wrong argument type %s (expected Module)", className(a))
			}
		}
		return c
	case "module_function":
		if len(args) == 0 {
			c.modFunc = true
			return nil
		}
		for _, n := range symArgs(in, args) {
			if m := c.imethods[n]; m != nil {
				c.smethods[n] = m
			}
		}
		return nil
	case "private", "public", "protected", "private_class_method", "public_class_method", "private_constant",
		"public_constant", "module_eval_noop", "freeze":
		if len(args) == 1 {
			return args[0]
		}
		return nil
	case "define_method":
		if len(args) == 0 {
			in.raise("ArgumentError", line, "wrong number of arguments (given 0, expected 1..2)")
		}
		n := in.toS(args[0])
		p := blk
		if len(args) > 1 {
			p, _ = args[1].(*rbProc)
		}
		if p == nil || p.blk == nil {
			return in.gap(line, "define_method without a block")
		}
		lex := lexOf(p.sc)
		if len(lex) == 0 || lex[len(lex)-1] != c {
			lex = append(append([]*rbUserClass{}, lex...), c)
		}
		c.imethods[n] = &rbMethod{proc: p, owner: c, name: n, lex: lex}
		return rbSym(n)
	case "alias_method":
		if len(args) == 2 {
			if m := c.findIMethod(in.toS(args[1])); m != nil {
				c.imethods[in.toS(args[0])] = m
			}
		}
		return rbSym(in.toS(args[0]))
	case "class_eval", "module_eval", "class_exec", "module_exec", "instance_eval":
		if blk == nil {
			return in.gap(line, c.name+"."+name+" with a string")
		}
		return in.callProcWithSelf(blk, c, &rbMethod{owner: c, name: name, lex: append(lexOf(blk.sc), c)}, args, nil)
	case "const_get":
		if v, ok := c.lookupConst(in.toS(args[0])); ok {
			return v
		}
		in.raise("NameError", line, "uninitialized constant %s::%s", c.name, in.toS(args[0]))
	case "const_set":
		c.consts[in.toS(args[0])] = args[1]
		return args[1]
	case "const_defined?":
		_, ok := c.lookupConst(in.toS(args[0]))
		return ok
	case "constants":
		var out []rbValue
		for _, k := range sortedKeys(c.consts) {
			out = append(out, rbSym(k))
		}
		return &rbArray{v: out}
	case "instance_methods", "public_instance_methods":
		var out []rbValue
		for _, k := range sortedKeys(c.imethods) {
			out = append(out, rbSym(k))
		}
		return &rbArray{v: out}
	case "method_defined?", "public_method_defined?", "instance_method_defined?":
		n := in.toS(args[0])
		return c.findIMethod(n) != nil || c.readers[n] || c.writers[strings.TrimSuffix(n, "=")]
	case "respond_to?":
		n := in.toS(args[0])
		return c.findSMethod(n) != nil || n == "new" && !c.module
	case "members":
		if c.isStruct() {
			var out []rbValue
			for _, f := range c.structFields() {
				out = append(out, rbSym(f))
			}
			return &rbArray{v: out}
		}
	case "is_a?", "kind_of?", "instance_of?":
		if k, ok := args[0].(*rbClass); ok {
			return k.name == "Module" || (!c.module && k.name == "Class") || k.name == "Object" || k.name == "BasicObject"
		}
		return false
	case "hash", "object_id", "__id__":
		return int64(len(c.name))
	case "nil?":
		return false
	case "tap", "then", "yield_self", "itself", "frozen?", "send", "public_send", "__send__":
		switch name {
		case "send", "public_send", "__send__":
			if len(args) == 0 {
				in.raise("ArgumentError", line, "no method name given")
			}
			return in.callClass(c, in.toS(args[0]), args[1:], blk, line)
		case "frozen?":
			return false
		}
		v, _ := in.callObject(c, name, args, blk, line)
		return v
	}
	if m := c.findSMethod("method_missing"); m != nil {
		return in.callMethod(m, c, append([]rbValue{rbSym(name)}, args...), blk, line)
	}
	in.raise("NoMethodError", line, "undefined method '%s' for %s %s", name, c.kindName(), c.name)
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var enumerableMethods = map[string]bool{
	"map": true, "collect": true, "select": true, "filter": true, "reject": true, "find": true,
	"detect": true, "each_with_index": true, "each_with_object": true, "to_a": true, "entries": true,
	"include?": true, "member?": true, "count": true, "first": true, "min": true, "max": true, "sort": true,
	"sort_by": true, "min_by": true, "max_by": true, "group_by": true, "partition": true, "reduce": true,
	"inject": true, "sum": true, "any?": true, "all?": true, "none?": true, "filter_map": true,
	"flat_map": true, "each_slice": true, "zip": true, "take": true, "drop": true, "uniq": true,
	"tally": true, "to_h": true, "to_set": true, "find_index": true, "each_entry": true, "minmax": true,
	"take_while": true, "drop_while": true, "chunk_while": true, "slice_when": true, "lazy": true,
}

func (in *rbInterp) callInstance(o *rbInstance, name string, args []rbValue, blk *rbProc, line int) rbValue {
	c := o.cls
	// methods and attr_* accessors, nearest class first
	setter, isSetter := strings.CutSuffix(name, "=")
	for _, k := range c.ancestors() {
		if m := k.imethods[name]; m != nil {
			return in.callMethod(m, o, args, blk, line)
		}
		if k.readers[name] && len(args) == 0 {
			return o.ivars["@"+name]
		}
		if isSetter && k.writers[setter] && len(args) == 1 {
			if o.frozen {
				in.raise("FrozenError", line, "can't modify frozen %s", c.name)
			}
			o.ivars["@"+setter] = args[0]
			return args[0]
		}
	}
	fields := c.structFields()
	if n, ok := strings.CutSuffix(name, "="); ok && len(args) == 1 && name != "==" && name != "!=" && name != "<=" && name != ">=" {
		if c.writers[n] || containsField(fields, n) {
			if o.frozen {
				in.raise("FrozenError", line, "can't modify frozen %s", c.name)
			}
			o.ivars["@"+n] = args[0]
			return args[0]
		}
	}
	if len(args) == 0 && (c.readers[name] || containsField(fields, name)) {
		return o.ivars["@"+name]
	}
	for _, k := range c.ancestors() {
		if k.readers[name] && len(args) == 0 {
			return o.ivars["@"+name]
		}
		if n, ok := strings.CutSuffix(name, "="); ok && k.writers[n] && len(args) == 1 {
			o.ivars["@"+n] = args[0]
			return args[0]
		}
	}
	if c.isStruct() {
		switch name {
		case "to_h":
			return in.structHash(o)
		case "to_a", "deconstruct", "values":
			return &rbArray{v: in.structValues(o)}
		case "members":
			var out []rbValue
			for _, f := range fields {
				out = append(out, rbSym(f))
			}
			return &rbArray{v: out}
		case "[]":
			k := in.toS(args[0])
			if i, ok := args[0].(int64); ok && int(i) < len(fields) {
				k = fields[i]
			}
			return o.ivars["@"+k]
		case "[]=":
			o.ivars["@"+in.toS(args[0])] = args[1]
			return args[1]
		case "each":
			for _, v := range in.structValues(o) {
				in.callProc(blk, []rbValue{v}, nil)
			}
			return o
		case "deconstruct_keys":
			return in.structHash(o)
		case "==", "eql?":
			p, ok := args[0].(*rbInstance)
			return ok && p.cls == c && rbEq(&rbArray{v: in.structValues(o)}, &rbArray{v: in.structValues(p)})
		case "!=":
			return !truthy(in.callInstance(o, "==", args, nil, line))
		}
	}
	if c.hasMixin("Comparable") {
		if cmp := c.findIMethod("<=>"); cmp != nil {
			r := func(other rbValue) int64 {
				v, ok := in.callMethod(cmp, o, []rbValue{other}, nil, line).(int64)
				if !ok {
					in.raise("ArgumentError", line, "comparison of %s with %s failed", c.name, className(other))
				}
				return v
			}
			switch name {
			case "<":
				return r(args[0]) < 0
			case "<=":
				return r(args[0]) <= 0
			case ">":
				return r(args[0]) > 0
			case ">=":
				return r(args[0]) >= 0
			case "==":
				return r(args[0]) == 0
			case "between?":
				return r(args[0]) >= 0 && r(args[1]) <= 0
			case "clamp":
				if r(args[0]) < 0 {
					return args[0]
				}
				if r(args[1]) > 0 {
					return args[1]
				}
				return o
			}
		}
	}
	if c.hasMixin("Enumerable") && enumerableMethods[name] {
		if each := c.findIMethod("each"); each != nil {
			var items []rbValue
			collect := &rbProc{native: func(a []rbValue, _ *rbProc) rbValue {
				if len(a) == 1 {
					items = append(items, a[0])
				} else {
					items = append(items, &rbArray{v: a})
				}
				return nil
			}}
			in.callMethod(each, o, nil, collect, line)
			return in.call(&rbArray{v: items}, name, args, blk, line)
		}
	}
	switch name {
	case "class":
		return c
	case "is_a?", "kind_of?", "instance_of?":
		switch k := args[0].(type) {
		case *rbUserClass:
			if name == "instance_of?" {
				return c == k
			}
			return c.isA(k)
		case *rbClass:
			if name == "instance_of?" {
				return false
			}
			return k.name == "Object" || k.name == "BasicObject" || k.name == "Kernel" ||
				(k.name == "Struct" && c.isStruct()) || c.hasMixin(k.name)
		}
		in.raise("TypeError", line, "class or module required")
	case "respond_to?":
		n := in.toS(args[0])
		if c.findIMethod(n) != nil || c.readers[n] || containsField(fields, n) {
			return true
		}
		if m := c.findIMethod("respond_to_missing?"); m != nil {
			return truthy(in.callMethod(m, o, []rbValue{rbSym(n), false}, nil, line))
		}
		return objectMethods[n] || kernelMethods[n] && n != "puts" && n != "print"
	case "==", "eql?", "equal?":
		return args[0] == rbValue(o)
	case "!=":
		return !truthy(in.callInstance(o, "==", args, nil, line))
	case "hash", "object_id", "__id__":
		return int64(fmt.Sprintf("%p", o)[len(fmt.Sprintf("%p", o))-1])
	case "to_s":
		return rbInspect(o)
	case "inspect":
		return rbInspect(o)
	case "instance_variable_get":
		return o.ivars[in.toS(args[0])]
	case "instance_variable_set":
		o.ivars[in.toS(args[0])] = args[1]
		return args[1]
	case "instance_variable_defined?":
		_, ok := o.ivars[in.toS(args[0])]
		return ok
	case "instance_variables":
		var out []rbValue
		for _, k := range sortedKeys(o.ivars) {
			out = append(out, rbSym(k))
		}
		return &rbArray{v: out}
	case "send", "public_send", "__send__":
		if len(args) == 0 {
			in.raise("ArgumentError", line, "no method name given")
		}
		return in.callInstance(o, in.toS(args[0]), args[1:], blk, line)
	case "freeze":
		o.frozen = true
		return o
	case "frozen?":
		return o.frozen
	case "dup", "clone":
		n := &rbInstance{cls: c, ivars: map[string]rbValue{}}
		for k, v := range o.ivars {
			n.ivars[k] = v
		}
		return n
	case "instance_eval", "instance_exec":
		if blk == nil {
			return in.gap(line, "instance_eval with a string on an object")
		}
		return in.callProcWithSelf(blk, o, &rbMethod{owner: c, name: name, lex: lexOf(blk.sc)}, args, nil)
	case "nil?", "tap", "then", "yield_self", "itself", "!", "===", "=~", "display":
		if name == "===" {
			return truthy(in.callInstance(o, "==", args, nil, line))
		}
		v, _ := in.callObject(o, name, args, blk, line)
		return v
	}
	if m := c.findIMethod("method_missing"); m != nil {
		return in.callMethod(m, o, append([]rbValue{rbSym(name)}, args...), blk, line)
	}
	in.raise("NoMethodError", line, "undefined method '%s' for an instance of %s", name, c.name)
	return nil
}

func containsField(fields []string, n string) bool {
	for _, f := range fields {
		if f == n {
			return true
		}
	}
	return false
}

// --- Struct -----------------------------------------------------------------

// structNew is Struct.new(:a, :b, keyword_init: true) { methods }.
func (in *rbInterp) structNew(args []rbValue, blk *rbProc, line int) rbValue {
	c := newUserClass("", false)
	c.builtin = "Struct"
	c.fields = []string{}
	for _, a := range args {
		switch v := a.(type) {
		case rbSym:
			c.fields = append(c.fields, string(v))
		case string:
			if len(c.fields) == 0 && v != "" && v[0] >= 'A' && v[0] <= 'Z' {
				return in.gap(line, "Struct.new with a class name")
			}
			c.fields = append(c.fields, v)
		case *rbHash:
			if ki, ok := v.get(rbSym("keyword_init")); ok {
				c.kwInit = truthy(ki)
			}
		default:
			in.raise("TypeError", line, "%s is not a symbol nor a string", rbInspect(a))
		}
	}
	if blk != nil {
		in.callProcWithSelf(blk, c, &rbMethod{owner: c, name: "Struct.new", lex: append(lexOf(blk.sc), c)}, nil, nil)
	}
	return c
}

// dataDefine is Data.define(:a, :b): a Struct whose members are required.
func (in *rbInterp) dataDefine(args []rbValue, blk *rbProc, line int) rbValue {
	c := in.structNew(args, blk, line)
	if cls, ok := c.(*rbUserClass); ok {
		cls.kwInit = false
		cls.consts["__data__"] = true
	}
	return c
}

func (in *rbInterp) structInit(o *rbInstance, args []rbValue, line int) {
	fields := o.cls.structFields()
	data := false
	for k := o.cls; k != nil; k = k.super {
		if _, ok := k.consts["__data__"]; ok {
			data = true
		}
	}
	if len(args) == 1 {
		if h, ok := args[0].(*rbHash); ok && (o.cls.kwInit || h.kw) {
			for i, k := range h.keys {
				n := in.toS(k)
				if !containsField(fields, n) {
					in.raise("ArgumentError", line, "unknown keywords: %s", n)
				}
				o.ivars["@"+n] = h.vals[i]
			}
			if data {
				for _, f := range fields {
					if _, ok := o.ivars["@"+f]; !ok {
						in.raise("ArgumentError", line, "missing keyword: :%s", f)
					}
				}
			}
			return
		}
	}
	if len(args) > len(fields) {
		in.raise("ArgumentError", line, "struct size differs")
	}
	if data && len(args) < len(fields) {
		in.raise("ArgumentError", line, "missing keyword: :%s", fields[len(args)])
	}
	for i, f := range fields {
		var v rbValue
		if i < len(args) {
			v = args[i]
		}
		o.ivars["@"+f] = v
	}
}

func (in *rbInterp) structValues(o *rbInstance) []rbValue {
	var out []rbValue
	for _, f := range o.cls.structFields() {
		out = append(out, o.ivars["@"+f])
	}
	return out
}

func (in *rbInterp) structHash(o *rbInstance) *rbHash {
	h := newHash()
	for _, f := range o.cls.structFields() {
		h.set(rbSym(f), o.ivars["@"+f])
	}
	return h
}

func inspectInstance(o *rbInstance) string {
	if o.cls.isStruct() {
		kind := "struct"
		for k := o.cls; k != nil; k = k.super {
			if _, ok := k.consts["__data__"]; ok {
				kind = "data"
			}
		}
		var parts []string
		for _, f := range o.cls.structFields() {
			parts = append(parts, f+"="+rbInspect(o.ivars["@"+f]))
		}
		name := o.cls.name
		if name != "" {
			name += " "
		}
		return "#<" + kind + " " + name + strings.Join(parts, ", ") + ">"
	}
	var parts []string
	for _, k := range sortedKeys(o.ivars) {
		parts = append(parts, k+"="+shallowInspect(o.ivars[k], 0))
	}
	if len(parts) == 0 {
		return "#<" + o.cls.name + ">"
	}
	return "#<" + o.cls.name + " " + strings.Join(parts, ", ") + ">"
}

// shallowInspect inspects an instance variable's value, showing objects
// inside it by class only, so objects that refer to each other terminate.
func shallowInspect(v rbValue, depth int) string {
	switch x := v.(type) {
	case *rbInstance:
		if x.cls.isStruct() && depth == 0 {
			return inspectInstance(x)
		}
		return "#<" + x.cls.name + ">"
	case *rbArray:
		if depth > 3 {
			return "[...]"
		}
		parts := make([]string, len(x.v))
		for i, e := range x.v {
			parts[i] = shallowInspect(e, depth+1)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *rbHash:
		if depth > 3 {
			return "{...}"
		}
		parts := make([]string, len(x.keys))
		for i, k := range x.keys {
			parts[i] = rbInspect(k) + " => " + shallowInspect(x.vals[i], depth+1)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return rbInspect(v)
}
