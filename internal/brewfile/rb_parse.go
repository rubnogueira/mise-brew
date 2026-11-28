package brewfile

import (
	"fmt"
	"strconv"
)

// --- AST --------------------------------------------------------------------

type node interface{}

type (
	nLit  struct{ v rbValue }
	nStr  struct{ parts []any } // string | node
	nXStr struct {
		parts []any
		line  int
	}
	nDSym  struct{ parts []any }
	nRegex struct {
		parts []any
		flags string
		line  int
	}
	nArray struct{ elems []node }
	nHash  struct {
		pairs []nPair
		bare  bool // keyword arguments (`f a: 1`), not a `{...}` literal
	}
	nPair struct {
		key, val node // key nil: **splat of val
	}
	nSplat     struct{ x node }
	nBlockPass struct{ x node }
	nSelf      struct{}
	nIVar      struct{ name string }
	nGVar      struct{ name string }
	nConst     struct {
		scope node // nil: lexical lookup; nTop: ::Name
		name  string
		line  int
	}
	nTop  struct{}
	nCall struct {
		recv    node // nil: self / function call
		name    string
		args    []node
		block   *nBlock
		parens  bool // written with ( ) or with arguments
		local   bool // a name the parser saw assigned: a variable, nil until set
		safeNav bool
		line    int
	}
	nBlock struct {
		params *nParams
		body   []node
		line   int
	}
	nParams struct {
		req     []string
		opt     []nOptParam
		rest    string
		post    []string
		kw      []nOptParam // kw with def nil: required
		kwrest  string
		block   string
		hasRest bool
		destr   map[string]*nDestructure // synthetic param name: |(a, b)|
		noSplat bool                     // `it`: an array argument is not taken apart
	}
	nDestructure struct {
		names []string
		splat int // index of *name, or -1
	}
	nOptParam struct {
		name string
		def  node
	}
	nAssign struct {
		target node // *nCall (local or attr/index), *nIVar, *nGVar, *nConst
		op     string
		val    node
		line   int
	}
	nMultiAssign struct {
		targets []node
		val     node
		line    int
	}
	nAnd struct{ l, r node }
	nOr  struct{ l, r node }
	nNot struct{ x node }
	nIf  struct {
		cond      node
		then, els []node
	}
	nWhile struct {
		cond    node
		body    []node
		until   bool
		doWhile bool
	}
	nFor struct {
		vars []string
		iter node
		body []node
		line int
	}
	nCase struct {
		subject node
		whens   []nWhen
		els     []node
		hasElse bool
	}
	nWhen struct {
		vals []node
		body []node
	}
	nRange struct {
		lo, hi node
		excl   bool
	}
	nDef struct {
		name      string
		params    *nParams
		body      *nBegin
		line      int
		singleton bool
	}
	nReturn struct{ v node }
	nNext   struct{ v node }
	nBreak  struct{ v node }
	nYield  struct {
		args []node
		line int
	}
	nBegin struct {
		body    []node
		rescues []nRescue
		elseB   []node
		ensure  []node
	}
	nRescue struct {
		classes []node
		varName string
		body    []node
	}
	nDefined struct{ x node }
	// class Foo < Bar / module Foo / class << self
	nClass struct {
		path   []string // A::B::Foo
		top    bool     // ::Foo
		super  node
		body   []node
		module bool
		sclass bool
		line   int
	}
	nRetry struct{ line int }
	nSuper struct {
		call     *nCall // args and block
		implicit bool   // bare `super`: the method's own arguments
		line     int
	}
	// case x; in pattern [if guard] ...; end
	nCaseIn struct {
		subject node
		clauses []inClause
		els     []node
		hasElse bool
		line    int
	}
	nLambda struct{ block *nBlock }
	nSeq    struct{ body []node }
	nFile   struct{}
	nLine   struct{ line int }
)

// --- parser -----------------------------------------------------------------

type parser struct {
	toks   []token
	pos    int
	noDo   int             // >0 while parsing command arguments or a loop condition
	locals map[string]bool // names assigned so far: `x -1` is then a subtraction
	// implicit block parameters seen in the block being parsed: `it` and
	// the highest _1.._9
	implicitIt  bool
	implicitMax int
}

// implicitParams gives a block without parameters the ones its body used:
// `{ it.name }` is `{ |it| it.name }`, `{ _1 + _2 }` is `{ |_1, _2| ... }`.
func (p *parser) implicitParams() func(b *nBlock) {
	savedIt, savedMax := p.implicitIt, p.implicitMax
	p.implicitIt, p.implicitMax = false, 0
	return func(b *nBlock) {
		if b.params == nil || (len(b.params.req) == 0 && len(b.params.opt) == 0 && !b.params.hasRest &&
			len(b.params.kw) == 0 && b.params.block == "") {
			switch {
			case p.implicitMax > 0:
				ps := &nParams{}
				for i := 1; i <= p.implicitMax; i++ {
					ps.req = append(ps.req, fmt.Sprintf("_%d", i))
				}
				b.params = ps
			case p.implicitIt:
				b.params = &nParams{req: []string{"it"}, noSplat: true}
			}
		}
		p.implicitIt, p.implicitMax = savedIt, savedMax
	}
}

func parseRuby(src string, firstLine int) (body []node, err error) {
	return parseRubyIn(nil, src, firstLine)
}

// parseRubyIn parses code nested in outer's (an interpolation), which sees
// outer's locals and reports the implicit block parameters it uses.
func parseRubyIn(outer *parser, src string, firstLine int) (body []node, err error) {
	toks, err := lexRuby(src, firstLine)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks, locals: map[string]bool{}}
	if outer != nil {
		p.locals = outer.locals
		defer func() {
			outer.implicitIt = outer.implicitIt || p.implicitIt
			outer.implicitMax = max(outer.implicitMax, p.implicitMax)
		}()
	}
	defer func() {
		if r := recover(); r != nil {
			se, ok := r.(*rbSyntaxError)
			if !ok {
				panic(r)
			}
			err = se
		}
	}()
	body = p.stmts()
	if t := p.cur(); t.kind != tEOF {
		p.fail("unexpected %s", t)
	}
	return body, nil
}

func (p *parser) cur() token { return p.toks[p.pos] }
func (p *parser) peekTok(n int) token {
	if p.pos+n < len(p.toks) {
		return p.toks[p.pos+n]
	}
	return p.toks[len(p.toks)-1]
}
func (p *parser) next() token {
	t := p.toks[p.pos]
	if p.pos < len(p.toks)-1 {
		p.pos++
	}
	return t
}
func (p *parser) fail(format string, a ...any) {
	panic(&rbSyntaxError{p.cur().line, sprintf(format, a...)})
}
func (p *parser) isOp(s string) bool { return p.cur().is(tOp, s) }
func (p *parser) isKw(s string) bool { return p.cur().is(tKw, s) }
func (p *parser) accept(kind tokKind, s string) bool {
	if p.cur().is(kind, s) {
		p.next()
		return true
	}
	return false
}
func (p *parser) expect(kind tokKind, s string) {
	if !p.accept(kind, s) {
		p.fail("expected %q, got %s", s, p.cur())
	}
}
func (p *parser) skipNL() {
	for p.cur().kind == tNL || p.isOp(";") {
		p.next()
	}
}
func (p *parser) skipTerms() { p.skipNL() }

// stmts parses statements up to a closing keyword or brace.
func (p *parser) stmts() []node {
	var out []node
	for {
		p.skipTerms()
		t := p.cur()
		if t.kind == tEOF || t.is(tOp, "}") || t.is(tOp, ")") {
			return out
		}
		if t.kind == tKw {
			switch t.s {
			case "end", "else", "elsif", "when", "in", "rescue", "ensure", "then":
				return out
			}
		}
		out = append(out, p.stmt())
		if c := p.cur(); c.kind != tNL && !c.is(tOp, ";") && c.kind != tEOF && !c.is(tOp, "}") && !c.is(tOp, ")") && !(c.kind == tKw && (c.s == "end" || c.s == "else" || c.s == "elsif" || c.s == "when" || c.s == "rescue" || c.s == "ensure" || c.s == "in" || c.s == "then")) {
			p.fail("unexpected %s", c)
		}
	}
}

func (p *parser) stmt() node {
	n := p.exprStmt()
	for {
		t := p.cur()
		if t.kind != tKw {
			return n
		}
		switch t.s {
		case "if":
			p.next()
			n = &nIf{cond: p.exprStmt(), then: []node{n}}
		case "unless":
			p.next()
			n = &nIf{cond: &nNot{p.exprStmt()}, then: []node{n}}
		case "while":
			p.next()
			_, isBegin := n.(*nBegin)
			n = &nWhile{cond: p.exprStmt(), body: []node{n}, doWhile: isBegin}
		case "until":
			p.next()
			_, isBegin := n.(*nBegin)
			n = &nWhile{cond: p.exprStmt(), body: []node{n}, until: true, doWhile: isBegin}
		case "rescue":
			p.next()
			n = &nBegin{body: []node{n}, rescues: []nRescue{{body: []node{p.exprStmt()}}}}
		default:
			return n
		}
	}
}

// exprStmt: not / and / or (lowest precedence).
func (p *parser) exprStmt() node {
	l := p.notExpr()
	for {
		switch {
		case p.isKw("and"):
			p.next()
			p.skipNL()
			l = &nAnd{l, p.notExpr()}
		case p.isKw("or"):
			p.next()
			p.skipNL()
			l = &nOr{l, p.notExpr()}
		default:
			return l
		}
	}
}

func (p *parser) notExpr() node {
	if p.accept(tKw, "not") {
		return &nNot{p.notExpr()}
	}
	return p.expr()
}

// expr: assignment and everything above `and`/`or`.
func (p *parser) expr() node {
	t := p.cur()
	// multiple assignment: a, b = ...
	if (t.kind == tIdent || t.kind == tIVar) && p.peekTok(1).is(tOp, ",") && p.looksLikeMultiAssign() {
		return p.multiAssign()
	}
	start := p.pos
	lhs := p.ternary()
	if op := p.cur(); op.kind == tOp {
		switch op.s {
		case "=", "+=", "-=", "*=", "/=", "%=", "||=", "&&=", "<<=", "|=", "&=", "**=", ">>=":
			if target := assignable(lhs); target != nil {
				p.next()
				p.skipNL()
				if c, ok := target.(*nCall); ok && c.recv == nil {
					p.locals[c.name] = true
				}
				val := p.exprNoAndOr()
				// `a = 1, 2` builds an array
				if op.s == "=" && p.isOp(",") {
					elems := []node{val}
					for p.accept(tOp, ",") {
						p.skipNL()
						elems = append(elems, p.argExpr())
					}
					val = &nArray{elems}
				}
				return &nAssign{target: target, op: op.s, val: val, line: op.line}
			}
			p.pos = start
			p.fail("can't assign to this expression")
		}
	}
	return lhs
}

func (p *parser) exprNoAndOr() node {
	if p.accept(tKw, "not") {
		return &nNot{p.exprNoAndOr()}
	}
	return p.expr()
}

func (p *parser) looksLikeMultiAssign() bool {
	depth := 0
	for i := p.pos; i < len(p.toks); i++ {
		t := p.toks[i]
		switch {
		case t.kind == tNL || t.kind == tEOF:
			return false
		case t.is(tOp, "(") || t.is(tOp, "[") || t.is(tOp, "{"):
			depth++
		case t.is(tOp, ")") || t.is(tOp, "]") || t.is(tOp, "}"):
			depth--
		case depth == 0 && t.is(tOp, "="):
			return true
		case depth == 0 && (t.kind == tKw || (t.kind == tOp && t.s != "," && t.s != "*")):
			return false
		}
	}
	return false
}

func (p *parser) multiAssign() node {
	line := p.cur().line
	var targets []node
	for {
		t := p.next()
		switch t.kind {
		case tIdent:
			p.locals[t.s] = true
			targets = append(targets, &nCall{name: t.s, line: t.line})
		case tIVar:
			targets = append(targets, &nIVar{t.s})
		default:
			p.fail("unsupported multiple assignment target %s", t)
		}
		if !p.accept(tOp, ",") || p.isOp("=") { // `a, b, = x`
			break
		}
	}
	p.expect(tOp, "=")
	p.skipNL()
	val := p.argExpr()
	if p.isOp(",") {
		elems := []node{val}
		for p.accept(tOp, ",") {
			elems = append(elems, p.argExpr())
		}
		val = &nArray{elems}
	}
	return &nMultiAssign{targets: targets, val: val, line: line}
}

func assignable(n node) node {
	switch x := n.(type) {
	case *nCall:
		if x.recv == nil && len(x.args) == 0 && !x.parens && x.block == nil {
			return x // local variable
		}
		if x.recv != nil && x.name == "[]" && x.block == nil {
			return x // index assignment
		}
		if x.recv != nil && len(x.args) == 0 && !x.parens && x.block == nil && isIdentName(x.name) {
			return x // attribute assignment
		}
	case *nIVar, *nGVar:
		return x
	case *nConst:
		return x
	}
	return nil
}

func isIdentName(s string) bool {
	if s == "" {
		return false
	}
	r := []rune(s)
	return isIdentStart(r[0])
}

func (p *parser) ternary() node {
	c := p.rangeExpr()
	if p.isOp("?") {
		p.next()
		p.skipNL()
		a := p.ternary()
		p.skipNL()
		if t := p.cur(); t.kind == tLabel {
			// `x ? a :b` lexed as a label-less symbol is rare; `x ? y: z` lexes y: as a label
			p.fail("unsupported ternary spacing")
		}
		p.expect(tOp, ":")
		p.skipNL()
		b := p.ternary()
		return &nIf{cond: c, then: []node{a}, els: []node{b}}
	}
	return c
}

func (p *parser) rangeExpr() node {
	l := p.orExpr()
	if p.isOp("..") || p.isOp("...") {
		excl := p.next().s == "..."
		var r node
		if t := p.cur(); t.kind != tNL && !t.is(tOp, ")") && !t.is(tOp, "]") {
			r = p.orExpr()
		}
		return &nRange{l, r, excl}
	}
	return l
}

func (p *parser) orExpr() node {
	l := p.andExpr()
	for p.isOp("||") {
		p.next()
		p.skipNL()
		l = &nOr{l, p.andExpr()}
	}
	return l
}

func (p *parser) andExpr() node {
	l := p.notOpExpr()
	for p.isOp("&&") {
		p.next()
		p.skipNL()
		l = &nAnd{l, p.notOpExpr()}
	}
	return l
}

func (p *parser) notOpExpr() node {
	if p.isKw("defined?") {
		p.next()
		paren := p.accept(tOp, "(")
		x := p.expr()
		if paren {
			p.expect(tOp, ")")
		}
		return &nDefined{x}
	}
	return p.equality()
}

func (p *parser) binCall(l node, op token, r node) node {
	return &nCall{recv: l, name: op.s, args: []node{r}, parens: true, line: op.line}
}

func (p *parser) equality() node {
	l := p.comparison()
	for {
		t := p.cur()
		if t.kind != tOp {
			return l
		}
		switch t.s {
		case "==", "===", "=~", "<=>":
			p.next()
			p.skipNL()
			l = p.binCall(l, t, p.comparison())
		case "!=":
			p.next()
			p.skipNL()
			l = &nNot{p.binCall(l, token{kind: tOp, s: "==", line: t.line}, p.comparison())}
		case "!~":
			p.next()
			p.skipNL()
			l = &nNot{p.binCall(l, token{kind: tOp, s: "=~", line: t.line}, p.comparison())}
		default:
			return l
		}
	}
}

func (p *parser) comparison() node {
	l := p.bitOr()
	for {
		t := p.cur()
		if t.kind == tOp && (t.s == "<" || t.s == "<=" || t.s == ">" || t.s == ">=") {
			p.next()
			p.skipNL()
			l = p.binCall(l, t, p.bitOr())
			continue
		}
		return l
	}
}

func (p *parser) bitOr() node {
	l := p.bitAnd()
	for {
		t := p.cur()
		if t.kind == tOp && (t.s == "|" || t.s == "^") {
			p.next()
			p.skipNL()
			l = p.binCall(l, t, p.bitAnd())
			continue
		}
		return l
	}
}

func (p *parser) bitAnd() node {
	l := p.shift()
	for {
		t := p.cur()
		if t.is(tOp, "&") {
			p.next()
			p.skipNL()
			l = p.binCall(l, t, p.shift())
			continue
		}
		return l
	}
}

func (p *parser) shift() node {
	l := p.additive()
	for {
		t := p.cur()
		if t.kind == tOp && (t.s == "<<" || t.s == ">>") {
			p.next()
			p.skipNL()
			l = p.binCall(l, t, p.additive())
			continue
		}
		return l
	}
}

func (p *parser) additive() node {
	l := p.multiplicative()
	for {
		t := p.cur()
		if t.kind == tOp && (t.s == "+" || t.s == "-") {
			p.next()
			p.skipNL()
			l = p.binCall(l, t, p.multiplicative())
			continue
		}
		return l
	}
}

func (p *parser) multiplicative() node {
	l := p.unary()
	for {
		t := p.cur()
		if t.kind == tOp && (t.s == "*" || t.s == "/" || t.s == "%") {
			p.next()
			p.skipNL()
			l = p.binCall(l, t, p.unary())
			continue
		}
		return l
	}
}

func (p *parser) unary() node {
	t := p.cur()
	if t.kind == tOp {
		switch t.s {
		case "!":
			p.next()
			return &nNot{p.unary()}
		case "-":
			p.next()
			if n := p.cur(); (n.kind == tInt || n.kind == tFloat) && !n.spaceBefore && !p.peekTok(1).is(tOp, "**") {
				// a negative literal binds tighter than a method call: -5.abs
				lit := p.primary().(*nLit)
				switch v := lit.v.(type) {
				case int64:
					lit.v = -v
				case float64:
					lit.v = -v
				}
				return p.postfixFrom(lit)
			}
			return &nCall{recv: p.unary(), name: "-@", parens: true, line: t.line}
		case "+":
			p.next()
			return p.unary()
		case "~":
			p.next()
			return &nCall{recv: p.unary(), name: "~", parens: true, line: t.line}
		case "&":
			// a block argument in a position we don't support
		}
	}
	return p.pow()
}

func (p *parser) pow() node {
	l := p.postfix()
	if t := p.cur(); t.is(tOp, "**") {
		p.next()
		p.skipNL()
		return p.binCall(l, t, p.unary())
	}
	return l
}

func (p *parser) postfix() node { return p.postfixFrom(p.primary()) }

// endsWithBlock: `list.find { ... } ["key"]` indexes the call's result.
func endsWithBlock(n node) bool {
	c, ok := n.(*nCall)
	return ok && c.block != nil
}

func (p *parser) postfixFrom(n node) node {
	for {
		t := p.cur()
		switch {
		case t.is(tOp, ".") || t.is(tOp, "&."):
			p.next()
			p.skipNL()
			name := p.next()
			var mname string
			switch name.kind {
			case tIdent, tConst, tKw:
				mname = name.s
			case tOp:
				switch name.s {
				case "(": // proc.()
					p.pos--
					mname = "call"
				case "+", "-", "*", "/", "%", "==", "<", ">", "<=", ">=", "<=>", "[", "!":
					mname = name.s
					if mname == "[" {
						p.expect(tOp, "]")
						mname = "[]"
					}
				default:
					p.fail("unexpected %s after '.'", name)
				}
			default:
				p.fail("unexpected %s after '.'", name)
			}
			call := &nCall{recv: n, name: mname, safeNav: t.s == "&.", line: name.line}
			// attribute assignment `obj.attr = v` is handled by expr()
			p.callArgs(call)
			n = call
		case t.is(tOp, "::"):
			p.next()
			name := p.next()
			switch name.kind {
			case tConst:
				if p.isOp("(") && !p.cur().spaceBefore {
					call := &nCall{recv: n, name: name.s, line: name.line}
					p.callArgs(call)
					n = call
				} else {
					n = &nConst{scope: n, name: name.s, line: name.line}
				}
			case tIdent:
				call := &nCall{recv: n, name: name.s, line: name.line}
				p.callArgs(call)
				n = call
			default:
				p.fail("unexpected %s after '::'", name)
			}
		case t.is(tOp, "[") && (!t.spaceBefore || endsWithBlock(n)):
			p.next()
			args := p.argList("]")
			n = &nCall{recv: n, name: "[]", args: args, parens: true, line: t.line}
		case t.is(tOp, "{") && p.canTakeBraceBlock(n):
			p.attachBlock(n, p.braceBlock())
		default:
			return n
		}
	}
}

func (p *parser) canTakeBraceBlock(n node) bool {
	c, ok := n.(*nCall)
	if !ok || c.block != nil {
		return false
	}
	if c.recv == nil && len(c.args) == 0 && !c.parens {
		return true // `foo { }`: a method call with a block
	}
	return c.parens || len(c.args) == 0
}

func (p *parser) attachBlock(n node, b *nBlock) {
	c, ok := n.(*nCall)
	if !ok {
		p.fail("block given to a non-call")
	}
	for _, a := range c.args {
		if _, ok := a.(*nBlockPass); ok {
			p.fail("both block arg and actual block given")
		}
	}
	c.block = b
}

// callArgs parses arguments after a method name: (args), command args, then
// an optional block.
func (p *parser) callArgs(c *nCall) {
	t := p.cur()
	command := false
	switch {
	case t.is(tOp, "(") && !t.spaceBefore:
		p.next()
		c.args = p.argList(")")
		c.parens = true
	case c.recv == nil && p.locals[c.name]:
		// a local variable, not a method call
		c.local = true
	case p.canStartCommandArg():
		c.args = p.commandArgs()
		c.parens = true
		command = true
	}
	// `foo bar { }` gives the block to bar, which already took it
	if !command && p.isOp("{") && p.canTakeBraceBlock(c) && !(c.recv == nil && p.locals[c.name] && !c.parens) {
		c.block = p.braceBlock()
	}
	if p.noDo == 0 && p.isKw("do") {
		c.block = p.doBlock()
	}
}

// canStartCommandArg: the current token begins an argument of a call written
// without parentheses (`brew "jq"`, `puts x`, `cask_args appdir: "~"`).
func (p *parser) canStartCommandArg() bool {
	t := p.cur()
	if !t.spaceBefore {
		return false
	}
	next := p.peekTok(1)
	switch t.kind {
	case tStr, tXStr, tSym, tInt, tFloat, tIdent, tConst, tIVar, tGVar, tLabel, tWords, tSyms, tRegex:
		return true
	case tKw:
		switch t.s {
		case "nil", "true", "false", "self", "not", "defined?", "__FILE__", "__LINE__", "lambda", "proc":
			return true
		case "if", "unless", "case", "while", "begin":
			return false
		}
	case tOp:
		switch t.s {
		case "[", "->", "::":
			return true
		case "(":
			return true
		case "-", "*", "**", "&", "!", ":":
			return !next.spaceBefore
		}
	}
	return false
}

// commandArgs parses `a, b, key: v` up to the end of the statement.
func (p *parser) commandArgs() []node {
	p.noDo++
	defer func() { p.noDo-- }()
	var args []node
	var hash *nHash
	for {
		t := p.cur()
		switch {
		case t.kind == tLabel:
			p.next()
			if p.cur().kind == tNL || p.cur().kind == tEOF || p.isKw("end") {
				// `f key:` at the end of a line: the value is the variable key
				if hash == nil {
					hash = &nHash{bare: true}
					args = append(args, hash)
				}
				hash.pairs = append(hash.pairs, nPair{key: &nLit{rbSym(t.s)}, val: &nCall{name: t.s, line: t.line}})
				return args
			}
			p.skipNL()
			if hash == nil {
				hash = &nHash{bare: true}
				args = append(args, hash)
			}
			hash.pairs = append(hash.pairs, nPair{key: &nLit{rbSym(t.s)}, val: p.argExprOrValueless(t)})
		case t.is(tOp, "**"):
			p.next()
			if hash == nil {
				hash = &nHash{bare: true}
				args = append(args, hash)
			}
			hash.pairs = append(hash.pairs, nPair{val: p.doubleSplatArg()})
		default:
			a := p.argExpr()
			if p.isOp("=>") {
				p.next()
				p.skipNL()
				if hash == nil {
					hash = &nHash{bare: true}
					args = append(args, hash)
				}
				hash.pairs = append(hash.pairs, nPair{key: a, val: p.argExpr()})
			} else {
				args = append(args, a)
			}
		}
		if !p.accept(tOp, ",") {
			break
		}
		p.skipNL()
	}
	return args
}

// argExprOrValueless handles Ruby 3.1's `f(x:)` shorthand.
func (p *parser) argExprOrValueless(label token) node {
	if t := p.cur(); t.is(tOp, ",") || t.is(tOp, ")") || t.kind == tNL {
		return &nCall{name: label.s, line: label.line}
	}
	return p.argExpr()
}

// argExpr is one argument: splats, block pass, or an expression without
// `and`/`or`.
func (p *parser) argExpr() node {
	switch {
	case p.isOp("*"):
		p.next()
		if p.anonymousForward() {
			return &nSplat{&nCall{name: "*"}}
		}
		return &nSplat{p.ternaryOrAssign()}
	case p.isOp("&"):
		p.next()
		if p.anonymousForward() {
			return &nBlockPass{&nCall{name: "&"}}
		}
		return &nBlockPass{p.ternaryOrAssign()}
	}
	return p.ternaryOrAssign()
}

func (p *parser) doubleSplatArg() node {
	if p.anonymousForward() {
		return &nCall{name: "**"}
	}
	return p.argExpr()
}

// anonymousForward: `f(*)`, `f(**)`, `f(&)` pass on the method's anonymous
// parameters.
func (p *parser) anonymousForward() bool {
	return p.isOp(")") || p.isOp(",")
}

func (p *parser) ternaryOrAssign() node {
	if p.isKw("not") {
		p.next()
		return &nNot{p.ternaryOrAssign()}
	}
	return p.expr()
}

// argList parses arguments up to closer: `)` or `]`.
func (p *parser) argList(closer string) []node {
	saved := p.noDo
	p.noDo = 0
	defer func() { p.noDo = saved }()
	var args []node
	var hash *nHash
	for {
		p.skipNL()
		if p.accept(tOp, closer) {
			return args
		}
		t := p.cur()
		switch {
		case t.is(tOp, "...") && p.peekTok(1).is(tOp, ")"):
			// g(...) forwards the method's arguments
			p.next()
			args = append(args, &nSplat{&nCall{name: "*"}},
				&nHash{bare: true, pairs: []nPair{{val: &nCall{name: "**"}}}}, &nBlockPass{&nCall{name: "&"}})
			continue
		case t.kind == tLabel:
			p.next()
			p.skipNL()
			if hash == nil {
				hash = &nHash{bare: closer == ")"}
				args = append(args, hash)
			}
			hash.pairs = append(hash.pairs, nPair{key: &nLit{rbSym(t.s)}, val: p.argExprOrValueless(t)})
		case t.is(tOp, "**"):
			p.next()
			if hash == nil {
				hash = &nHash{bare: closer == ")"}
				args = append(args, hash)
			}
			hash.pairs = append(hash.pairs, nPair{val: p.doubleSplatArg()})
		default:
			a := p.argExpr()
			p.skipNL()
			if p.isOp("=>") {
				p.next()
				p.skipNL()
				if hash == nil {
					hash = &nHash{bare: closer == ")"}
					args = append(args, hash)
				}
				hash.pairs = append(hash.pairs, nPair{key: a, val: p.argExpr()})
			} else {
				args = append(args, a)
			}
		}
		p.skipNL()
		if p.accept(tOp, closer) {
			return args
		}
		p.expect(tOp, ",")
	}
}

// paramDefault parses a parameter's default; in |block params| it stops
// before the closing |.
func (p *parser) paramDefault(closer string) node {
	if closer == "|" {
		return p.additive()
	}
	return p.ternary()
}

func (p *parser) blockParams() *nParams {
	if !p.accept(tOp, "|") {
		return nil
	}
	ps := &nParams{}
	if p.accept(tOp, "|") {
		return ps
	}
	p.params(ps, "|")
	return ps
}

// params parses a parameter list up to closer (`|` or `)` or a newline for
// unparenthesized def parameters).
func (p *parser) params(ps *nParams, closer string) {
	for {
		p.skipNL()
		t := p.next()
		switch {
		case t.kind == tIdent:
			p.locals[t.s] = true
			if p.isOp("=") {
				p.next()
				ps.opt = append(ps.opt, nOptParam{t.s, p.paramDefault(closer)})
			} else if ps.hasRest || len(ps.opt) > 0 {
				ps.post = append(ps.post, t.s)
			} else {
				ps.req = append(ps.req, t.s)
			}
		case t.kind == tLabel:
			var def node
			if c := p.cur(); !c.is(tOp, ",") && !c.is(tOp, closer) && c.kind != tNL {
				def = p.paramDefault(closer)
			}
			ps.kw = append(ps.kw, nOptParam{t.s, def})
		case t.is(tOp, "*"):
			ps.hasRest = true
			if p.cur().kind == tIdent {
				ps.rest = p.next().s
			} else if closer != "|" {
				ps.rest = "*" // anonymous, forwarded with f(*)
			}
		case t.is(tOp, "**"):
			if p.cur().kind == tIdent {
				ps.kwrest = p.next().s
			} else {
				ps.kwrest = "**"
			}
		case t.is(tOp, "&"):
			if p.cur().kind == tIdent {
				ps.block = p.next().s
			} else {
				ps.block = "&" // anonymous, forwarded with f(&)
			}
		case t.is(tOp, "("):
			d := &nDestructure{splat: -1}
			for !p.accept(tOp, ")") {
				if p.accept(tOp, "*") {
					d.splat = len(d.names)
				}
				n := p.next()
				if n.kind != tIdent {
					p.fail("unexpected %s in destructuring parameters", n)
				}
				p.locals[n.s] = true
				d.names = append(d.names, n.s)
				p.accept(tOp, ",")
			}
			if ps.destr == nil {
				ps.destr = map[string]*nDestructure{}
			}
			syn := fmt.Sprintf("(destructure %d)", len(ps.req)+len(ps.post))
			ps.destr[syn] = d
			if ps.hasRest || len(ps.opt) > 0 {
				ps.post = append(ps.post, syn)
			} else {
				ps.req = append(ps.req, syn)
			}
		case t.is(tOp, "..."):
			// def f(...): forwarded with g(...)
			ps.hasRest, ps.rest, ps.kwrest, ps.block = true, "*", "**", "&"
		case t.is(tOp, closer):
			return
		default:
			p.fail("unexpected %s in parameters", t)
		}
		if p.accept(tOp, ",") {
			continue
		}
		if closer == "\n" && (p.cur().kind == tNL || p.isOp(";")) {
			return
		}
		p.expect(tOp, closer)
		return
	}
}

// blockLocals: a block sees the variables around it, and its own (and its
// parameters) end with it.
func (p *parser) blockLocals() func() {
	outer := p.locals
	p.locals = make(map[string]bool, len(outer))
	for k := range outer {
		p.locals[k] = true
	}
	return func() { p.locals = outer }
}

// scopeLocals: a def or class body starts with no local variables.
func (p *parser) scopeLocals() func() {
	outer := p.locals
	p.locals = map[string]bool{}
	return func() { p.locals = outer }
}

func (p *parser) braceBlock() *nBlock {
	line := p.cur().line
	p.expect(tOp, "{")
	saved := p.noDo
	p.noDo = 0
	defer func() { p.noDo = saved }()
	defer p.blockLocals()()
	done := p.implicitParams()
	b := &nBlock{params: p.blockParams(), line: line}
	b.body = p.stmts()
	p.expect(tOp, "}")
	done(b)
	return b
}

func (p *parser) doBlock() *nBlock {
	line := p.cur().line
	p.expect(tKw, "do")
	saved := p.noDo
	p.noDo = 0
	defer func() { p.noDo = saved }()
	defer p.blockLocals()()
	p.skipNLKeepParams()
	done := p.implicitParams()
	b := &nBlock{params: p.blockParams(), line: line}
	body := p.bodyWithRescue()
	p.expect(tKw, "end")
	if len(body.rescues) > 0 || body.ensure != nil {
		b.body = []node{body}
	} else {
		b.body = body.body
	}
	done(b)
	return b
}

func (p *parser) skipNLKeepParams() {
	for p.cur().kind == tNL {
		p.next()
	}
}

// bodyWithRescue parses statements with optional rescue/else/ensure clauses
// (begin...end, def...end, do...end).
func (p *parser) bodyWithRescue() *nBegin {
	b := &nBegin{body: p.stmts()}
	for p.isKw("rescue") {
		p.next()
		r := nRescue{}
		for t := p.cur(); t.kind == tConst || t.is(tOp, "::"); t = p.cur() {
			r.classes = append(r.classes, p.postfix())
			if !p.accept(tOp, ",") {
				break
			}
		}
		if p.accept(tOp, "=>") {
			r.varName = p.next().s
			p.locals[r.varName] = true
		}
		p.accept(tKw, "then")
		r.body = p.stmts()
		b.rescues = append(b.rescues, r)
	}
	if p.isKw("else") {
		p.next()
		b.elseB = p.stmts()
	}
	if p.isKw("ensure") {
		p.next()
		b.ensure = p.stmts()
		if b.ensure == nil {
			b.ensure = []node{}
		}
	}
	return b
}

func (p *parser) strParts(parts []strPart) []any {
	var out []any
	for _, sp := range parts {
		if !sp.isCode {
			out = append(out, sp.lit)
			continue
		}
		body, err := parseRubyIn(p, sp.code, sp.line)
		if err != nil {
			panic(err)
		}
		out = append(out, &nSeq{body})
	}
	return out
}

func (p *parser) primary() node {
	t := p.cur()
	switch t.kind {
	case tInt:
		p.next()
		v, err := strconv.ParseInt(t.s, 0, 64)
		if err != nil {
			p.fail("bad integer %s", t.s)
		}
		return &nLit{v}
	case tFloat:
		p.next()
		v, _ := strconv.ParseFloat(t.s, 64)
		return &nLit{v}
	case tStr:
		p.next()
		n := &nStr{parts: p.strParts(t.parts)}
		// adjacent string literals concatenate: "a" "b"
		for p.cur().kind == tStr && p.cur().spaceBefore {
			n.parts = append(n.parts, p.strParts(p.next().parts)...)
		}
		return n
	case tXStr:
		p.next()
		return &nXStr{parts: p.strParts(t.parts), line: t.line}
	case tSym:
		p.next()
		parts := p.strParts(t.parts)
		if len(parts) == 1 {
			if s, ok := parts[0].(string); ok {
				return &nLit{rbSym(s)}
			}
		}
		return &nDSym{parts}
	case tRegex:
		p.next()
		return &nRegex{parts: p.strParts(t.parts), flags: t.s, line: t.line}
	case tWords:
		p.next()
		a := &nArray{}
		for _, w := range t.words {
			a.elems = append(a.elems, &nLit{w})
		}
		for _, w := range t.wordParts {
			a.elems = append(a.elems, &nStr{parts: p.strParts(w)})
		}
		return a
	case tSyms:
		p.next()
		a := &nArray{}
		for _, w := range t.words {
			a.elems = append(a.elems, &nLit{rbSym(w)})
		}
		for _, w := range t.wordParts {
			a.elems = append(a.elems, &nDSym{parts: p.strParts(w)})
		}
		return a
	case tIVar:
		p.next()
		return &nIVar{t.s}
	case tGVar:
		p.next()
		return &nGVar{t.s}
	case tLabel:
		// a braceless hash as an expression statement is not valid Ruby; it is
		// an argument list, so it only appears through commandArgs.
		p.fail("unexpected label %s:", t.s)
	case tConst:
		p.next()
		if p.isOp("(") && !p.cur().spaceBefore {
			c := &nCall{name: t.s, line: t.line}
			p.callArgs(c)
			return c
		}
		if p.cur().kind == tStr && p.cur().spaceBefore && (t.s == "Integer" || t.s == "String" || t.s == "Array" || t.s == "Float") {
			c := &nCall{name: t.s, line: t.line}
			p.callArgs(c)
			return c
		}
		return &nConst{name: t.s, line: t.line}
	case tIdent:
		p.next()
		c := &nCall{name: t.s, line: t.line}
		if !p.locals[t.s] {
			if t.s == "it" && !p.isOp("(") {
				p.implicitIt = true
			} else if len(t.s) == 2 && t.s[0] == '_' && t.s[1] >= '1' && t.s[1] <= '9' {
				p.implicitMax = max(p.implicitMax, int(t.s[1]-'0'))
			}
		}
		if t.s == "lambda" || t.s == "proc" {
			p.callArgs(c)
			return c
		}
		p.callArgs(c)
		return c
	case tKw:
		return p.keyword()
	case tOp:
		switch t.s {
		case "(":
			p.next()
			saved := p.noDo
			p.noDo = 0
			body := p.stmts()
			p.noDo = saved
			p.expect(tOp, ")")
			if len(body) == 1 {
				return body[0]
			}
			return &nSeq{body}
		case "[":
			p.next()
			return &nArray{p.argList("]")}
		case "{":
			return p.hashLit()
		case "::":
			p.next()
			name := p.next()
			if name.kind != tConst {
				p.fail("unexpected %s after '::'", name)
			}
			return &nConst{scope: &nTop{}, name: name.s, line: name.line}
		case "->":
			p.next()
			ps := &nParams{}
			if p.accept(tOp, "(") {
				if !p.accept(tOp, ")") {
					p.params(ps, ")")
				}
			}
			var b *nBlock
			if p.isOp("{") {
				b = p.braceBlock()
			} else if p.isKw("do") {
				b = p.doBlock()
			} else {
				p.fail("expected lambda body")
			}
			b.params = ps
			return &nLambda{b}
		case "..", "...":
			// beginless range
			excl := p.next().s == "..."
			return &nRange{nil, p.orExpr(), excl}
		case "*":
			p.next()
			return &nSplat{p.ternary()}
		}
	}
	p.fail("unexpected %s", t)
	return nil
}

func (p *parser) hashLit() node {
	p.expect(tOp, "{")
	h := &nHash{}
	for {
		p.skipNL()
		if p.accept(tOp, "}") {
			return h
		}
		t := p.cur()
		switch {
		case t.kind == tLabel:
			p.next()
			p.skipNL()
			if c := p.cur(); c.is(tOp, ",") || c.is(tOp, "}") {
				h.pairs = append(h.pairs, nPair{key: &nLit{rbSym(t.s)}, val: &nCall{name: t.s, line: t.line}})
			} else {
				h.pairs = append(h.pairs, nPair{key: &nLit{rbSym(t.s)}, val: p.argExpr()})
			}
		case t.is(tOp, "**"):
			p.next()
			h.pairs = append(h.pairs, nPair{val: p.ternary()})
		default:
			k := p.argExpr()
			p.skipNL()
			p.expect(tOp, "=>")
			p.skipNL()
			h.pairs = append(h.pairs, nPair{key: k, val: p.argExpr()})
		}
		p.skipNL()
		if p.accept(tOp, "}") {
			return h
		}
		p.expect(tOp, ",")
	}
}

func (p *parser) keyword() node {
	t := p.next()
	switch t.s {
	case "nil":
		return &nLit{nil}
	case "true":
		return &nLit{true}
	case "false":
		return &nLit{false}
	case "self":
		return &nSelf{}
	case "__FILE__":
		return &nFile{}
	case "__LINE__":
		return &nLine{t.line}
	case "if", "unless":
		return p.ifRest(t.s == "unless")
	case "while", "until":
		p.noDo++
		cond := p.exprStmt()
		p.noDo--
		p.accept(tKw, "do")
		body := p.stmts()
		p.expect(tKw, "end")
		return &nWhile{cond: cond, body: body, until: t.s == "until"}
	case "for":
		var vars []string
		for {
			v := p.next()
			if v.kind != tIdent {
				p.fail("unsupported for loop variable %s", v)
			}
			vars = append(vars, v.s)
			p.locals[v.s] = true
			if !p.accept(tOp, ",") {
				break
			}
		}
		p.expect(tKw, "in")
		p.noDo++
		iter := p.exprStmt()
		p.noDo--
		p.accept(tKw, "do")
		body := p.stmts()
		p.expect(tKw, "end")
		return &nFor{vars: vars, iter: iter, body: body, line: t.line}
	case "case":
		c := &nCase{}
		if p.cur().kind != tNL {
			c.subject = p.exprStmt()
		}
		p.skipNL()
		if p.isKw("in") {
			return p.caseIn(c.subject, t.line)
		}
		for p.accept(tKw, "when") {
			w := nWhen{}
			for {
				p.skipNL()
				w.vals = append(w.vals, p.argExpr())
				if !p.accept(tOp, ",") {
					break
				}
			}
			p.accept(tKw, "then")
			w.body = p.stmts()
			c.whens = append(c.whens, w)
		}
		if p.accept(tKw, "else") {
			c.els = p.stmts()
			c.hasElse = true
		}
		p.expect(tKw, "end")
		return c
	case "begin":
		b := p.bodyWithRescue()
		p.expect(tKw, "end")
		return b
	case "def":
		return p.def(t)
	case "return", "next", "break":
		var v node
		if c := p.cur(); c.kind != tNL && !c.is(tOp, ";") && !c.is(tOp, "}") && !(c.kind == tKw && (c.s == "if" || c.s == "unless" || c.s == "end")) {
			v = p.expr()
			if p.isOp(",") {
				elems := []node{v}
				for p.accept(tOp, ",") {
					elems = append(elems, p.argExpr())
				}
				v = &nArray{elems}
			}
		}
		switch t.s {
		case "return":
			return &nReturn{v}
		case "next":
			return &nNext{v}
		}
		return &nBreak{v}
	case "yield":
		y := &nYield{line: t.line}
		c := &nCall{}
		p.callArgs(c)
		y.args = c.args
		return y
	case "defined?":
		paren := p.accept(tOp, "(")
		x := p.expr()
		if paren {
			p.expect(tOp, ")")
		}
		return &nDefined{x}
	case "not":
		return &nNot{p.expr()}
	case "class", "module":
		c := &nClass{module: t.s == "module", line: t.line}
		if !c.module && p.accept(tOp, "<<") {
			c.sclass = true
			c.super = p.expr() // the object whose singleton class this is
		} else {
			c.top = p.accept(tOp, "::")
			for {
				n := p.next()
				if n.kind != tConst {
					p.fail("unexpected %s after %s", n, t.s)
				}
				c.path = append(c.path, n.s)
				if !p.accept(tOp, "::") {
					break
				}
			}
			if !c.module && p.accept(tOp, "<") {
				c.super = p.expr()
			}
		}
		restore := p.scopeLocals()
		c.body = p.stmts()
		restore()
		p.expect(tKw, "end")
		return c
	case "super":
		c := &nCall{name: "super", line: t.line}
		p.callArgs(c)
		return &nSuper{call: c, implicit: !c.parens, line: t.line}
	case "retry":
		return &nRetry{line: t.line}
	case "then":
		p.fail("unexpected then")
	}
	p.fail("%s is not supported", t.s)
	return nil
}

func (p *parser) ifRest(unless bool) node {
	p.noDo++
	cond := p.exprStmt()
	p.noDo--
	p.accept(tKw, "then")
	n := &nIf{cond: cond, then: p.stmts()}
	if unless {
		n.cond = &nNot{cond}
	}
	switch {
	case p.isKw("elsif"):
		if unless {
			p.fail("elsif after unless")
		}
		p.next()
		n.els = []node{p.ifRest(false)}
		return n
	case p.accept(tKw, "else"):
		n.els = p.stmts()
	}
	p.expect(tKw, "end")
	return n
}

func (p *parser) def(t token) node {
	d := &nDef{line: t.line, params: &nParams{}}
	defer p.scopeLocals()()
	name := p.next()
	if (name.is(tKw, "self") || name.is(tIdent, "self") || name.kind == tConst) && p.isOp(".") {
		p.expect(tOp, ".")
		name = p.next()
		d.singleton = true
	}
	switch name.kind {
	case tIdent, tConst, tKw:
		d.name = name.s
	case tLabel:
		p.fail("unsupported def")
	case tOp:
		d.name = name.s
		if name.s == "[" && p.accept(tOp, "]") {
			d.name = "[]" // def [](key), def []=(key, value)
		}
	default:
		p.fail("unexpected %s after def", name)
	}
	if p.isOp("=") && !p.cur().spaceBefore {
		p.next()
		d.name += "="
	}
	switch {
	case p.isOp("("):
		p.next()
		if !p.accept(tOp, ")") {
			p.params(d.params, ")")
		}
	case p.cur().kind != tNL && !p.isOp(";") && !p.isOp("="):
		p.params(d.params, "\n")
	}
	if p.accept(tOp, "=") {
		// endless method
		p.skipNL()
		d.body = &nBegin{body: []node{p.stmt()}}
		return d
	}
	d.body = p.bodyWithRescue()
	p.expect(tKw, "end")
	return d
}

func sprintf(format string, a ...any) string { return fmt.Sprintf(format, a...) }
