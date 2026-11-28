package brewfile

import "fmt"

// Pattern matching: `case value; in pattern [if guard] then ...; end`.
// Supported: value patterns (anything `===` matches: literals, ranges,
// classes, regexps), variable binding, `_`, `^pin`, `a | b`, `pattern => var`,
// array patterns `[a, *rest, b]`, hash patterns `{os: "mac", arch:, **rest}`
// and `Const(...)` / `Const[...]` on arrays, hashes and Structs.

type (
	inClause struct {
		pat         pattern
		guard       node
		guardUnless bool
		body        []node
	}
	pattern interface{}
	pValue  struct{ x node }
	pBind   struct{ name string } // "_" binds nothing
	pPin    struct{ x node }
	pAlt    struct{ alts []pattern }
	pAs     struct {
		p    pattern
		name string
	}
	pArray struct {
		konst      node
		pre, post  []pattern
		rest       string
		hasRest    bool
		restIsBind bool
	}
	pHash struct {
		konst   node
		keys    []string
		vals    []pattern // nil: bind the key's name
		rest    string
		hasRest bool
		restNil bool
	}
)

func (p *parser) caseIn(subject node, line int) node {
	c := &nCaseIn{subject: subject, line: line}
	for p.accept(tKw, "in") {
		cl := inClause{pat: p.topPattern()}
		if p.accept(tKw, "if") {
			cl.guard = p.expr()
		} else if p.accept(tKw, "unless") {
			cl.guard, cl.guardUnless = p.expr(), true
		}
		p.accept(tKw, "then")
		cl.body = p.stmts()
		c.clauses = append(c.clauses, cl)
		p.skipNL()
	}
	if p.accept(tKw, "else") {
		c.els = p.stmts()
		c.hasElse = true
	}
	p.expect(tKw, "end")
	return c
}

// topPattern: `in a, b` is an array pattern and `in key: v` a hash pattern
// without brackets.
func (p *parser) topPattern() pattern {
	if p.cur().kind == tLabel || p.isOp("**") {
		return p.hashPatternBody(nil, "")
	}
	first := p.pattern()
	if !p.isOp(",") {
		if s, ok := first.(*pArray); ok && s.konst == nil && s.hasRest && len(s.pre) == 0 && s.post == nil && s.restIsBind {
			return s // `in *rest`
		}
		return first
	}
	arr := &pArray{}
	p.addArrayElem(arr, first)
	for p.accept(tOp, ",") {
		if p.cur().kind == tNL || p.isKw("then") {
			break
		}
		p.addArrayElem(arr, p.arrayElem())
	}
	return arr
}

func (p *parser) addArrayElem(arr *pArray, e pattern) {
	if s, ok := e.(*pArray); ok && s.restIsBind {
		if arr.hasRest {
			p.fail("unexpected * in pattern")
		}
		arr.hasRest, arr.rest, arr.post = true, s.rest, []pattern{}
		return
	}
	if arr.hasRest {
		arr.post = append(arr.post, e)
	} else {
		arr.pre = append(arr.pre, e)
	}
}

// arrayElem parses an element, where `*name` is the rest.
func (p *parser) arrayElem() pattern {
	if p.accept(tOp, "*") {
		r := &pArray{hasRest: true, restIsBind: true}
		if p.cur().kind == tIdent {
			r.rest = p.next().s
			p.locals[r.rest] = true
		}
		return r
	}
	return p.pattern()
}

func (p *parser) pattern() pattern {
	pat := p.patternPrimary()
	if p.isOp("|") {
		alt := &pAlt{alts: []pattern{pat}}
		for p.accept(tOp, "|") {
			alt.alts = append(alt.alts, p.patternPrimary())
		}
		pat = alt
	}
	for p.accept(tOp, "=>") {
		n := p.next()
		if n.kind != tIdent {
			p.fail("unexpected %s after =>", n)
		}
		p.locals[n.s] = true
		pat = &pAs{p: pat, name: n.s}
	}
	return pat
}

func (p *parser) patternPrimary() pattern {
	t := p.cur()
	switch {
	case t.is(tOp, "["):
		p.next()
		return p.arrayPatternBody(nil, "]")
	case t.is(tOp, "{"):
		p.next()
		return p.hashPatternBody(nil, "}")
	case t.is(tOp, "^"):
		p.next()
		if p.accept(tOp, "(") {
			x := p.expr()
			p.expect(tOp, ")")
			return &pPin{x}
		}
		n := p.next()
		switch n.kind {
		case tIdent:
			return &pPin{&nCall{name: n.s, line: n.line}}
		case tIVar:
			return &pPin{&nIVar{n.s}}
		}
		p.fail("unexpected %s after ^", n)
	case t.kind == tIdent && !p.peekTok(1).is(tOp, "(") && !p.peekTok(1).is(tOp, "."):
		p.next()
		if t.s != "_" {
			p.locals[t.s] = true
		}
		return &pBind{t.s}
	case t.kind == tConst:
		p.next()
		var k node = &nConst{name: t.s, line: t.line}
		for p.isOp("::") && p.peekTok(1).kind == tConst {
			p.next()
			n := p.next()
			k = &nConst{scope: k, name: n.s, line: n.line}
		}
		if c := p.cur(); !c.spaceBefore && (c.is(tOp, "(") || c.is(tOp, "[")) {
			p.next()
			closer := map[string]string{"(": ")", "[": "]"}[c.s]
			if p.cur().kind == tLabel || p.isOp("**") {
				return p.hashPatternBody(k, closer)
			}
			return p.arrayPatternBody(k, closer)
		}
		return p.rangePattern(k)
	}
	return p.rangePattern(p.additive())
}

// rangePattern turns `lo..hi` (either end optional) into a value pattern.
func (p *parser) rangePattern(lo node) pattern {
	for _, op := range []string{"..", "..."} {
		if p.accept(tOp, op) {
			var hi node
			if c := p.cur(); c.kind != tNL && !c.is(tKw, "then") && !c.is(tKw, "if") && !c.is(tOp, ",") &&
				!c.is(tOp, "|") && !c.is(tOp, "]") && !c.is(tOp, "}") && !c.is(tOp, ")") {
				hi = p.additive()
			}
			return &pValue{&nRange{lo: lo, hi: hi, excl: op == "..."}}
		}
	}
	return &pValue{lo}
}

func (p *parser) arrayPatternBody(konst node, closer string) pattern {
	arr := &pArray{konst: konst}
	for {
		p.skipNL()
		if p.accept(tOp, closer) {
			return arr
		}
		p.addArrayElem(arr, p.arrayElem())
		p.skipNL()
		if !p.accept(tOp, ",") {
			p.skipNL()
			p.expect(tOp, closer)
			return arr
		}
	}
}

func (p *parser) hashPatternBody(konst node, closer string) pattern {
	h := &pHash{konst: konst}
	for {
		p.skipNL()
		if closer != "" && p.accept(tOp, closer) {
			return h
		}
		switch t := p.cur(); {
		case t.is(tOp, "**"):
			p.next()
			h.hasRest = true
			if p.accept(tKw, "nil") {
				h.restNil = true
			} else if p.cur().kind == tIdent {
				h.rest = p.next().s
				p.locals[h.rest] = true
			}
		case t.kind == tLabel:
			p.next()
			h.keys = append(h.keys, t.s)
			if c := p.cur(); c.kind == tNL || c.is(tOp, ",") || c.is(tKw, "then") || c.is(tKw, "if") ||
				c.is(tKw, "unless") || (closer != "" && c.is(tOp, closer)) {
				p.locals[t.s] = true
				h.vals = append(h.vals, nil)
			} else {
				h.vals = append(h.vals, p.pattern())
			}
		default:
			p.fail("unexpected %s in hash pattern", t)
		}
		if closer == "" {
			if !p.accept(tOp, ",") {
				return h
			}
			continue
		}
		p.skipNL()
		if !p.accept(tOp, ",") {
			p.skipNL()
			p.expect(tOp, closer)
			return h
		}
	}
}

// --- matching -----------------------------------------------------------------

func (in *rbInterp) evalCaseIn(x *nCaseIn, sc *scope) rbValue {
	v := in.eval(x.subject, sc)
	in.patFail, in.patKeyFail = "", false
	for _, cl := range x.clauses {
		if !in.matchPattern(cl.pat, v, sc, x.line) {
			continue
		}
		if cl.guard != nil && truthy(in.eval(cl.guard, sc)) == cl.guardUnless {
			continue
		}
		return in.evalBody(cl.body, sc)
	}
	if x.hasElse {
		return in.evalBody(x.els, sc)
	}
	// as Ruby does, a single pattern says why it did not match
	if len(x.clauses) == 1 && in.patFail != "" {
		class := "NoMatchingPatternError"
		if in.patKeyFail {
			class = "NoMatchingPatternKeyError"
		}
		in.raise(class, x.line, "%s: %s", rbInspect(v), in.patFail)
	}
	in.raise("NoMatchingPatternError", x.line, "%s", rbInspect(v))
	return nil
}

func (in *rbInterp) patternFailed(why string, a ...any) bool {
	in.patFail = fmt.Sprintf(why, a...)
	return false
}

func (in *rbInterp) matchPattern(pat pattern, v rbValue, sc *scope, line int) bool {
	if u, ok := v.(*rbUnknown); ok {
		panic(u)
	}
	switch x := pat.(type) {
	case *pValue:
		pv := in.eval(x.x, sc)
		r := in.caseEq(pv, v, line)
		if u, ok := r.(*rbUnknown); ok {
			panic(u)
		}
		if !truthy(r) {
			return in.patternFailed("%s === %s does not return true", rbInspect(pv), rbInspect(v))
		}
		return true
	case *pBind:
		if x.name != "_" {
			sc.assign(x.name, v)
		}
		return true
	case *pPin:
		return rbEq(in.eval(x.x, sc), v)
	case *pAlt:
		for _, a := range x.alts {
			if in.matchPattern(a, v, sc, line) {
				return true
			}
		}
		return false
	case *pAs:
		if !in.matchPattern(x.p, v, sc, line) {
			return false
		}
		sc.assign(x.name, v)
		return true
	case *pArray:
		if x.konst != nil && !truthy(in.caseEq(in.eval(x.konst, sc), v, line)) {
			return false
		}
		arr, ok := in.deconstruct(v, line)
		if !ok {
			return false
		}
		n := len(x.pre) + len(x.post)
		if len(arr) < n || (!x.hasRest && len(arr) != n) {
			want := fmt.Sprint(n)
			if x.hasRest {
				want += "+"
			}
			return in.patternFailed("%s length mismatch (given %d, expected %s)", rbInspect(&rbArray{v: arr}), len(arr), want)
		}
		for i, e := range x.pre {
			if !in.matchPattern(e, arr[i], sc, line) {
				return false
			}
		}
		for i, e := range x.post {
			if !in.matchPattern(e, arr[len(arr)-len(x.post)+i], sc, line) {
				return false
			}
		}
		if x.hasRest && x.rest != "" {
			sc.assign(x.rest, &rbArray{v: append([]rbValue{}, arr[len(x.pre):len(arr)-len(x.post)]...)})
		}
		return true
	case *pHash:
		if x.konst != nil && !truthy(in.caseEq(in.eval(x.konst, sc), v, line)) {
			return false
		}
		h, ok := in.deconstructKeys(v, line)
		if !ok {
			return false
		}
		used := map[string]bool{}
		for i, k := range x.keys {
			val, ok := h.get(rbSym(k))
			if !ok {
				in.patKeyFail = true
				return in.patternFailed("key not found: %s", rbInspect(rbSym(k)))
			}
			used[k] = true
			if x.vals[i] == nil {
				sc.assign(k, val)
			} else if !in.matchPattern(x.vals[i], val, sc, line) {
				return false
			}
		}
		rest := newHash()
		for i, k := range h.keys {
			if s, ok := k.(rbSym); !ok || !used[string(s)] {
				rest.set(k, h.vals[i])
			}
		}
		if x.restNil && len(rest.keys) > 0 {
			return false
		}
		if x.rest != "" {
			sc.assign(x.rest, rest)
		}
		return true
	}
	return false
}

// deconstruct is #deconstruct: arrays, and Structs as their values.
func (in *rbInterp) deconstruct(v rbValue, line int) ([]rbValue, bool) {
	switch x := v.(type) {
	case *rbArray:
		return x.v, true
	case *rbInstance:
		if x.cls.isStruct() {
			return in.structValues(x), true
		}
		if m := x.cls.findIMethod("deconstruct"); m != nil {
			if a, ok := in.callMethod(m, x, nil, nil, line).(*rbArray); ok {
				return a.v, true
			}
		}
	}
	return nil, false
}

// deconstructKeys is #deconstruct_keys: hashes, and Structs by member.
func (in *rbInterp) deconstructKeys(v rbValue, line int) (*rbHash, bool) {
	switch x := v.(type) {
	case *rbHash:
		return x, true
	case *rbInstance:
		if x.cls.isStruct() {
			return in.structHash(x), true
		}
		if m := x.cls.findIMethod("deconstruct_keys"); m != nil {
			if h, ok := in.callMethod(m, x, []rbValue{nil}, nil, line).(*rbHash); ok {
				return h, true
			}
		}
	}
	return nil, false
}
