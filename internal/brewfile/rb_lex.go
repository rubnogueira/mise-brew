package brewfile

// A lexer for the subset of Ruby that Brewfiles are written in. Together with
// rb_parse.go and rb_eval.go it lets mise-brew evaluate a Brewfile the way
// `brew bundle` does (Ruby's instance_eval on a DSL object) without a Ruby
// installation. Anything outside the subset is reported, never guessed at
// silently, so destructive commands can refuse to act on a partial result.

import (
	"fmt"
	"strings"
	"unicode"
)

type tokKind int

const (
	tEOF tokKind = iota
	tNL
	tIdent // local variable or method name, may end in ? or !
	tConst // Constant
	tIVar  // @ivar
	tGVar  // $global
	tInt   // 12
	tFloat // 1.5
	tStr   // "..." '...' %q() %Q() (parts carry interpolation)
	tXStr  // `...` %x()
	tSym   // :sym :"sym" (parts carry interpolation)
	tLabel // key: (s is the key)
	tRegex // /re/flags %r{}
	tWords // %w[] %W[] (words)
	tSyms  // %i[] %I[]
	tKw    // keyword
	tOp    // operator or punctuation
)

var rbKeywords = map[string]bool{
	"if": true, "elsif": true, "else": true, "unless": true, "end": true,
	"case": true, "when": true, "in": true, "then": true, "while": true, "until": true,
	"do": true, "begin": true, "rescue": true, "ensure": true, "def": true,
	"return": true, "next": true, "break": true, "and": true, "or": true,
	"not": true, "nil": true, "true": true, "false": true, "self": true,
	"yield": true, "for": true, "class": true, "module": true, "redo": true,
	"retry": true, "defined?": true, "__FILE__": true, "__LINE__": true,
	"alias": true, "undef": true, "super": true, "BEGIN": true, "END": true,
}

// strPart is a literal piece or an interpolated `#{code}` of a string.
type strPart struct {
	lit    string
	code   string
	isCode bool
	line   int
}

type token struct {
	kind        tokKind
	s           string
	parts       []strPart
	words       []string
	wordParts   [][]strPart // %W[] / %I[] words with interpolation
	spaceBefore bool
	line        int
}

func (t token) is(kind tokKind, s string) bool { return t.kind == kind && t.s == s }

func (t token) String() string {
	switch t.kind {
	case tEOF:
		return "end-of-input"
	case tNL:
		return "newline"
	case tStr:
		return "string"
	}
	return fmt.Sprintf("%q", t.s)
}

type rbSyntaxError struct {
	line int
	msg  string
}

func (e *rbSyntaxError) Error() string { return fmt.Sprintf("line %d: %s", e.line, e.msg) }

type lexer struct {
	src    []rune
	pos    int
	line   int
	toks   []token
	parens []rune // open ( [ {, and inside them do-blocks ('d') and the end-closed keywords in those ('k')
	space  bool
	inRe   bool // reading a %r{} body: escapes stay as written
}

func lexRuby(src string, firstLine int) (toks []token, err error) {
	defer func() {
		if r := recover(); r != nil {
			se, ok := r.(*rbSyntaxError)
			if !ok {
				panic(r)
			}
			err = se
		}
	}()
	lx := &lexer{src: []rune(src), line: firstLine}
	lx.run()
	return lx.toks, nil
}

func (lx *lexer) fail(format string, a ...any) {
	panic(&rbSyntaxError{lx.line, fmt.Sprintf(format, a...)})
}

func (lx *lexer) peek(off int) rune {
	if lx.pos+off < len(lx.src) && lx.pos+off >= 0 {
		return lx.src[lx.pos+off]
	}
	return 0
}

func (lx *lexer) emit(t token) {
	t.spaceBefore = lx.space
	if t.line == 0 {
		t.line = lx.line
	}
	lx.toks = append(lx.toks, t)
	lx.space = false
}

func (lx *lexer) last() *token {
	if len(lx.toks) == 0 {
		return nil
	}
	return &lx.toks[len(lx.toks)-1]
}

// valueEnded reports whether the previous token ends an operand, which
// decides whether `/`, `%`, `[`, `-`, `:` and `?` start a literal or are
// operators.
func (lx *lexer) valueEnded() bool {
	t := lx.last()
	if t == nil {
		return false
	}
	switch t.kind {
	case tIdent, tConst, tIVar, tGVar, tInt, tFloat, tStr, tXStr, tSym, tRegex, tWords, tSyms:
		return true
	case tKw:
		return t.s == "end" || t.s == "self" || t.s == "nil" || t.s == "true" || t.s == "false" || t.s == "__FILE__"
	case tOp:
		return t.s == ")" || t.s == "]" || t.s == "}"
	}
	return false
}

// lastIsCommand reports an identifier that may take command arguments
// (`foo /re/`, `foo -1`, `foo [1]`, `foo :sym`).
func (lx *lexer) lastIsCommand() bool {
	t := lx.last()
	return t != nil && t.kind == tIdent && lx.space
}

// continues reports whether a newline after the previous token is not a
// statement break.
func (lx *lexer) continues() bool {
	if n := len(lx.parens); n > 0 && (lx.parens[n-1] == '(' || lx.parens[n-1] == '[') {
		return true
	}
	t := lx.last()
	if t == nil {
		return true
	}
	switch t.kind {
	case tNL:
		return true
	case tOp:
		switch t.s {
		case ")", "]", "}":
			return false
		}
		return true
	case tKw:
		switch t.s {
		case "and", "or", "not", "if", "unless", "while", "until": // `x if` + newline + condition
			return true
		}
	}
	return false
}

// nextLineStartsWithDot looks past blank lines and comments for a leading
// `.meth` or `&.meth`, which continues the previous line.
func (lx *lexer) nextLineStartsWithDot() bool {
	i := lx.pos
	for i < len(lx.src) {
		c := lx.src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == '#':
			for i < len(lx.src) && lx.src[i] != '\n' {
				i++
			}
		case c == '.':
			return i+1 < len(lx.src) && lx.src[i+1] != '.'
		case c == '&':
			return i+1 < len(lx.src) && lx.src[i+1] == '.'
		default:
			return false
		}
	}
	return false
}

func isIdentStart(c rune) bool { return c == '_' || unicode.IsLetter(c) }
func isIdentChar(c rune) bool  { return c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c) }

var rbOps = []string{
	"**=", "<=>", "===", "...", "<<=", ">>=", "&&=", "||=", "&.",
	"**", "==", "!=", ">=", "<=", "&&", "||", "<<", ">>", "=~", "!~", "+=", "-=", "*=", "/=", "%=", "|=", "&=",
	"::", "..", "=>", "->",
	"+", "-", "*", "/", "%", "=", "<", ">", "!", "&", "|", "^", "~", "?", ":", ",", ".", ";", "(", ")", "[", "]", "{", "}",
}

func (lx *lexer) run() {
	atLineStart := true
	for lx.pos < len(lx.src) {
		c := lx.peek(0)
		if atLineStart {
			if lx.hasPrefix("=begin") {
				lx.skipBlockComment()
				continue
			}
			if lx.hasPrefix("__END__") && (lx.peek(7) == '\n' || lx.peek(7) == 0 || lx.peek(7) == '\r') {
				break
			}
		}
		atLineStart = false
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			lx.pos++
			lx.space = true
		case c == '\\' && lx.peek(1) == '\n':
			lx.pos += 2
			lx.line++
			lx.space = true
		case c == '\\' && lx.peek(1) == '\r' && lx.peek(2) == '\n':
			lx.pos += 3
			lx.line++
			lx.space = true
		case c == '#':
			for lx.pos < len(lx.src) && lx.src[lx.pos] != '\n' {
				lx.pos++
			}
		case c == '\n':
			lx.pos++
			if !lx.continues() && !lx.nextLineStartsWithDot() {
				lx.emit(token{kind: tNL, s: "\n"})
			}
			lx.line++
			lx.space = true
			atLineStart = true
		case unicode.IsDigit(c):
			lx.number()
		case c == '"':
			lx.pos++
			lx.emit(token{kind: tStr, parts: lx.quoted('"', 0, true), line: lx.line})
			lx.maybeStringLabel()
		case c == '\'':
			lx.pos++
			lx.emit(token{kind: tStr, parts: lx.quoted('\'', 0, false), line: lx.line})
			lx.maybeStringLabel()
		case c == '`':
			lx.pos++
			lx.emit(token{kind: tXStr, parts: lx.quoted('`', 0, true), line: lx.line})
		case c == '@':
			start := lx.pos
			lx.pos++
			if lx.peek(0) == '@' {
				lx.pos++
			}
			for isIdentChar(lx.peek(0)) {
				lx.pos++
			}
			lx.emit(token{kind: tIVar, s: string(lx.src[start:lx.pos])})
		case c == '$':
			start := lx.pos
			lx.pos++
			if isIdentChar(lx.peek(0)) {
				for isIdentChar(lx.peek(0)) {
					lx.pos++
				}
			} else {
				lx.pos++ // $? $0 $! ...
			}
			lx.emit(token{kind: tGVar, s: string(lx.src[start:lx.pos])})
		case isIdentStart(c):
			lx.ident()
		case c == ':' && lx.peek(1) == '"':
			lx.pos += 2
			lx.emit(token{kind: tSym, parts: lx.quoted('"', 0, true), line: lx.line})
		case c == ':' && lx.peek(1) == '\'':
			lx.pos += 2
			lx.emit(token{kind: tSym, parts: lx.quoted('\'', 0, false), line: lx.line})
		case c == ':' && lx.peek(1) != ':' && (isIdentStart(lx.peek(1)) || strings.ContainsRune("+-*/<=>![%&|^~", lx.peek(1)) || ((lx.peek(1) == '@' || lx.peek(1) == '$') && isIdentStart(lx.peek(2)))) && (!lx.valueEnded() || lx.lastIsCommand() || lx.space) && !(lx.space && lx.peek(1) == ' '):
			lx.symbol()
		case c == '%' && (!lx.valueEnded() || (lx.lastIsCommand() && lx.peek(1) != ' ' && lx.peek(1) != '=')) && lx.percentLiteral():
		case c == '/' && !lx.afterDefKeyword() && (!lx.valueEnded() || (lx.lastIsCommand() && lx.peek(1) != ' ' && lx.peek(1) != '=')):
			lx.pos++
			parts := lx.quoted('/', 0, true)
			flags := lx.regexFlags()
			lx.emit(token{kind: tRegex, parts: parts, s: flags})
		case c == '?' && !lx.valueEnded() && lx.peek(1) != 0 && !unicode.IsSpace(lx.peek(1)) && !isIdentChar(lx.peek(2)):
			// character literal ?a
			lx.emit(token{kind: tStr, parts: []strPart{{lit: string(lx.peek(1))}}})
			lx.pos += 2
		case c == '<' && lx.peek(1) == '<' && (lx.peek(2) == '~' || lx.peek(2) == '-' || isIdentStart(lx.peek(2)) || lx.peek(2) == '"' || lx.peek(2) == '\'') && (!lx.valueEnded() || lx.lastIsCommand()):
			lx.heredoc()
		default:
			lx.op()
		}
	}
	lx.emit(token{kind: tNL, s: "\n"})
	lx.emit(token{kind: tEOF})
}

func (lx *lexer) hasPrefix(s string) bool {
	return strings.HasPrefix(string(lx.src[lx.pos:min(len(lx.src), lx.pos+len(s))]), s)
}

func (lx *lexer) skipBlockComment() {
	for lx.pos < len(lx.src) {
		end := lx.pos
		for end < len(lx.src) && lx.src[end] != '\n' {
			end++
		}
		line := string(lx.src[lx.pos:end])
		lx.pos = end
		if lx.pos < len(lx.src) {
			lx.pos++
			lx.line++
		}
		if strings.HasPrefix(line, "=end") {
			return
		}
	}
}

func (lx *lexer) number() {
	start := lx.pos
	isFloat := false
	if lx.peek(0) == '0' && (lx.peek(1) == 'x' || lx.peek(1) == 'X' || lx.peek(1) == 'b' || lx.peek(1) == 'o') {
		lx.pos += 2
		for isIdentChar(lx.peek(0)) {
			lx.pos++
		}
		lx.emit(token{kind: tInt, s: strings.ReplaceAll(string(lx.src[start:lx.pos]), "_", "")})
		return
	}
	for unicode.IsDigit(lx.peek(0)) || (lx.peek(0) == '_' && unicode.IsDigit(lx.peek(1))) {
		lx.pos++
	}
	if lx.peek(0) == '.' && unicode.IsDigit(lx.peek(1)) {
		isFloat = true
		lx.pos++
		for unicode.IsDigit(lx.peek(0)) || (lx.peek(0) == '_' && unicode.IsDigit(lx.peek(1))) {
			lx.pos++
		}
	}
	if (lx.peek(0) == 'e' || lx.peek(0) == 'E') && (unicode.IsDigit(lx.peek(1)) || ((lx.peek(1) == '-' || lx.peek(1) == '+') && unicode.IsDigit(lx.peek(2)))) {
		isFloat = true
		lx.pos += 2
		for unicode.IsDigit(lx.peek(0)) {
			lx.pos++
		}
	}
	s := strings.ReplaceAll(string(lx.src[start:lx.pos]), "_", "")
	if isFloat {
		lx.emit(token{kind: tFloat, s: s})
	} else {
		lx.emit(token{kind: tInt, s: s})
	}
}

func (lx *lexer) ident() {
	start := lx.pos
	for isIdentChar(lx.peek(0)) {
		lx.pos++
	}
	// method names may end in ? or ! (but not `!=`, `?:` ternaries, `!~`)
	if (lx.peek(0) == '?' || lx.peek(0) == '!') && lx.peek(1) != '=' && lx.peek(1) != '~' {
		if lx.peek(0) == '!' || !(lx.peek(1) == ':' && lx.peek(2) != ':') {
			lx.pos++
		}
	}
	s := string(lx.src[start:lx.pos])
	prev := lx.last()
	afterDot := prev != nil && prev.kind == tOp && (prev.s == "." || prev.s == "&." || (prev.s == "::" && !unicode.IsUpper([]rune(s)[0])))
	afterDef := prev != nil && prev.is(tKw, "def")
	// a label `key:` (not `key::`, and not a ternary's `? a : b`)
	if lx.peek(0) == ':' && lx.peek(1) != ':' && !afterDot {
		lx.pos++
		lx.emit(token{kind: tLabel, s: s})
		return
	}
	switch {
	case rbKeywords[s] && !afterDot && !afterDef:
		lx.trackBlock(s)
		lx.emit(token{kind: tKw, s: s})
	case unicode.IsUpper([]rune(s)[0]):
		lx.emit(token{kind: tConst, s: s})
	default:
		lx.emit(token{kind: tIdent, s: s})
	}
}

// maybeStringLabel turns `"key": value` into a label.
func (lx *lexer) maybeStringLabel() {
	if lx.peek(0) != ':' || lx.peek(1) == ':' {
		return
	}
	t := lx.last()
	for _, p := range t.parts {
		if p.isCode {
			return
		}
	}
	if n := len(lx.parens); n == 0 || lx.parens[n-1] == '[' {
		// only inside a call or hash; elsewhere it is a ternary's `:`
		if n == 0 && lx.peek(1) != ' ' {
			return
		}
	}
	var b strings.Builder
	for _, p := range t.parts {
		b.WriteString(p.lit)
	}
	lx.pos++
	t.kind, t.s, t.parts = tLabel, b.String(), nil
}

func (lx *lexer) symbol() {
	lx.pos++ // ':'
	start := lx.pos
	if lx.peek(0) == '@' || lx.peek(0) == '$' { // :@ivar, :$gvar
		lx.pos++
	}
	if isIdentStart(lx.peek(0)) {
		for isIdentChar(lx.peek(0)) {
			lx.pos++
		}
		if lx.peek(0) == '?' || lx.peek(0) == '!' || (lx.peek(0) == '=' && lx.peek(1) != '>' && lx.peek(1) != '=' && lx.peek(1) != '~') {
			lx.pos++
		}
	} else {
		for _, op := range []string{"[]=", "[]", "<=>", "===", "==", "=~", "!=", "<<", ">>", "<=", ">=", "**", "+", "-", "*", "/", "%", "<", ">", "!", "&", "|", "^", "~"} {
			if lx.hasPrefix(op) {
				lx.pos += len([]rune(op))
				break
			}
		}
	}
	lx.emit(token{kind: tSym, parts: []strPart{{lit: string(lx.src[start:lx.pos])}}})
}

func closerOf(c rune) rune {
	switch c {
	case '(':
		return ')'
	case '[':
		return ']'
	case '{':
		return '}'
	case '<':
		return '>'
	}
	return c
}

// percentLiteral lexes %w[] %i[] %q() %Q() %() %r{} %x(); false if `%` is
// not a literal here.
func (lx *lexer) percentLiteral() bool {
	kind := lx.peek(1)
	delim := kind
	skip := 2
	if strings.ContainsRune("wWiIqQrxs", kind) {
		delim = lx.peek(2)
		skip = 3
	} else {
		kind = 'Q'
	}
	if delim == 0 || isIdentChar(delim) || unicode.IsSpace(delim) {
		return false
	}
	lx.pos += skip
	line := lx.line
	closer := closerOf(delim)
	open := delim
	if closer == delim {
		open = 0
	}
	switch kind {
	case 'w', 'W', 'i', 'I':
		parts := lx.quoted(closer, open, kind == 'W' || kind == 'I')
		var words []string
		k := tWords
		if kind == 'i' || kind == 'I' {
			k = tSyms
		}
		if hasCode(parts) {
			lx.emit(token{kind: k, wordParts: splitWords(parts), line: line})
			return true
		}
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.lit)
		}
		words = strings.Fields(b.String())
		lx.emit(token{kind: k, words: words, line: line})
	case 'q':
		lx.emit(token{kind: tStr, parts: lx.quoted(closer, open, false), line: line})
	case 'Q':
		lx.emit(token{kind: tStr, parts: lx.quoted(closer, open, true), line: line})
	case 's':
		lx.emit(token{kind: tSym, parts: lx.quoted(closer, open, false), line: line})
	case 'x':
		lx.emit(token{kind: tXStr, parts: lx.quoted(closer, open, true), line: line})
	case 'r':
		lx.inRe = true
		parts := lx.quoted(closer, open, true)
		lx.inRe = false
		lx.emit(token{kind: tRegex, parts: parts, s: lx.regexFlags(), line: line})
	}
	return true
}

func (lx *lexer) regexFlags() string {
	start := lx.pos
	for strings.ContainsRune("imxounse", lx.peek(0)) && lx.peek(0) != 0 {
		lx.pos++
	}
	return string(lx.src[start:lx.pos])
}

// quoted reads up to the closing delimiter. open (when non-zero) nests.
// interp enables #{...} and backslash escapes of double-quoted strings.
func (lx *lexer) quoted(closer, open rune, interp bool) []strPart {
	var parts []strPart
	var b strings.Builder
	depth := 0
	regex := closer == '/' || lx.inRe
	for {
		if lx.pos >= len(lx.src) {
			lx.fail("unterminated string")
		}
		c := lx.src[lx.pos]
		switch {
		case c == '\n':
			lx.line++
			b.WriteRune(c)
			lx.pos++
		case c == '\\':
			n := lx.peek(1)
			lx.pos += 2
			if n == '\n' {
				lx.line++
			}
			if !interp {
				if n == closer || n == '\\' || (open != 0 && n == open) {
					b.WriteRune(n)
				} else {
					b.WriteRune('\\')
					b.WriteRune(n)
				}
				continue
			}
			if regex {
				if n == '/' {
					b.WriteRune('/')
				} else {
					b.WriteRune('\\')
					b.WriteRune(n)
				}
				continue
			}
			switch n {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case 'e':
				b.WriteByte(0x1b)
			case 's':
				b.WriteByte(' ')
			case '0', '1', '2', '3', '4', '5', '6', '7':
				// \NNN: an octal byte (\0 is NUL)
				v := int(n - '0')
				for k := 0; k < 2 && lx.peek(0) >= '0' && lx.peek(0) <= '7'; k++ {
					v = v*8 + int(lx.peek(0)-'0')
					lx.pos++
				}
				b.WriteByte(byte(v))
			case 'x':
				v, k := 0, 0
				for ; k < 2 && isHex(lx.peek(0)); k++ {
					v = v*16 + hexVal(lx.peek(0))
					lx.pos++
				}
				if k == 0 {
					b.WriteRune('x')
				} else {
					b.WriteByte(byte(v))
				}
			case 'a':
				b.WriteByte(7)
			case 'b':
				b.WriteByte(8)
			case 'f':
				b.WriteByte('\f')
			case 'v':
				b.WriteByte('\v')
			case '\n':
			case 'u':
				lx.unicodeEscape(&b)
			default:
				b.WriteRune(n)
			}
		case interp && c == '#' && lx.peek(1) == '{':
			if b.Len() > 0 {
				parts = append(parts, strPart{lit: b.String()})
				b.Reset()
			}
			lx.pos += 2
			line := lx.line
			start := lx.pos
			lx.skipCode()
			parts = append(parts, strPart{code: string(lx.src[start : lx.pos-1]), isCode: true, line: line})
		case open != 0 && c == open:
			depth++
			b.WriteRune(c)
			lx.pos++
		case c == closer:
			lx.pos++
			if depth > 0 {
				depth--
				b.WriteRune(c)
				continue
			}
			if b.Len() > 0 || len(parts) == 0 {
				parts = append(parts, strPart{lit: b.String()})
			}
			return parts
		default:
			b.WriteRune(c)
			lx.pos++
		}
	}
}

func (lx *lexer) unicodeEscape(b *strings.Builder) {
	readHex := func(max int) rune {
		var r rune
		n := 0
		for n < max {
			c := lx.peek(0)
			var d rune
			switch {
			case c >= '0' && c <= '9':
				d = c - '0'
			case c >= 'a' && c <= 'f':
				d = c - 'a' + 10
			case c >= 'A' && c <= 'F':
				d = c - 'A' + 10
			default:
				return r
			}
			r = r*16 + d
			lx.pos++
			n++
		}
		return r
	}
	if lx.peek(0) == '{' {
		lx.pos++
		for lx.peek(0) != '}' && lx.peek(0) != 0 {
			for lx.peek(0) == ' ' {
				lx.pos++
			}
			b.WriteRune(readHex(6))
			for lx.peek(0) == ' ' {
				lx.pos++
			}
		}
		lx.pos++
		return
	}
	b.WriteRune(readHex(4))
}

// skipCode skips an interpolated #{...} body, honouring nested braces and
// strings; it stops after the closing brace.
func (lx *lexer) skipCode() {
	depth := 0
	for lx.pos < len(lx.src) {
		c := lx.src[lx.pos]
		lx.pos++
		switch c {
		case '\n':
			lx.line++
		case '{':
			depth++
		case '}':
			if depth == 0 {
				return
			}
			depth--
		case '"', '\'', '`':
			for lx.pos < len(lx.src) && lx.src[lx.pos] != c {
				if lx.src[lx.pos] == '\\' {
					lx.pos++
				}
				lx.pos++
			}
			lx.pos++
		}
	}
	lx.fail("unterminated interpolation")
}

// heredoc lexes <<~ID, <<-ID and <<ID; the body starts on the next line.
func (lx *lexer) heredoc() {
	lx.pos += 2
	squiggly, dash := false, false
	switch lx.peek(0) {
	case '~':
		squiggly = true
		lx.pos++
	case '-':
		dash = true
		lx.pos++
	}
	interp := true
	var id string
	switch q := lx.peek(0); q {
	case '"', '\'':
		interp = q == '"'
		lx.pos++
		start := lx.pos
		for lx.peek(0) != q && lx.peek(0) != 0 {
			lx.pos++
		}
		id = string(lx.src[start:lx.pos])
		lx.pos++
	default:
		start := lx.pos
		for isIdentChar(lx.peek(0)) {
			lx.pos++
		}
		id = string(lx.src[start:lx.pos])
	}
	// the body: from the next newline to the terminator line
	nl := lx.pos
	for nl < len(lx.src) && lx.src[nl] != '\n' {
		nl++
	}
	if nl >= len(lx.src) {
		lx.fail("unterminated heredoc")
	}
	i := nl + 1
	var lines []string
	bodyLine := lx.line + 1
	end := -1
	for i <= len(lx.src) {
		j := i
		for j < len(lx.src) && lx.src[j] != '\n' {
			j++
		}
		l := string(lx.src[i:j])
		check := l
		if squiggly || dash {
			check = strings.TrimLeft(l, " \t")
		}
		if strings.TrimRight(check, "\r") == id {
			end = j
			break
		}
		lines = append(lines, l)
		if j >= len(lx.src) {
			break
		}
		i = j + 1
	}
	if end < 0 {
		lx.fail("unterminated heredoc %s", id)
	}
	if squiggly {
		// Ruby measures indentation in columns (a tab reaches the next
		// multiple of 8) and never splits a tab
		width := func(l string) int {
			col := 0
			for _, c := range l {
				switch c {
				case ' ':
					col++
				case '\t':
					col = (col/8 + 1) * 8
				default:
					return col
				}
			}
			return col
		}
		indent := -1
		for _, l := range lines {
			if strings.TrimSpace(l) == "" {
				continue
			}
			if n := width(l); indent < 0 || n < indent {
				indent = n
			}
		}
		for k, l := range lines {
			if strings.TrimSpace(l) == "" && width(l) <= indent {
				lines[k] = ""
				continue
			}
			col, i := 0, 0
			for i < len(l) && col < indent {
				next := col + 1
				if l[i] == '\t' {
					next = (col/8 + 1) * 8
				} else if l[i] != ' ' {
					break
				}
				if next > indent {
					break
				}
				col = next
				i++
			}
			lines[k] = l[i:]
		}
	}
	body := strings.Join(lines, "\n")
	if len(lines) > 0 {
		body += "\n"
	}
	var parts []strPart
	if interp {
		sub := &lexer{src: append([]rune(body), '\x01'), line: bodyLine}
		parts = sub.quoted('\x01', 0, true)
	} else {
		parts = []strPart{{lit: body}}
	}
	lx.emit(token{kind: tStr, parts: parts})
	// splice: the rest of the opening line stays, the body is removed
	rest := append([]rune{}, lx.src[lx.pos:nl+1]...)
	tail := lx.src[min(end+1, len(lx.src)):]
	newSrc := append(append(append([]rune{}, lx.src[:lx.pos]...), rest...), tail...)
	lx.src = newSrc
	// line accounting: the body lines vanish from the stream; count them so
	// later tokens keep their real line numbers
	lx.pendingLines(len(lines) + 1)
}

// pendingLines adds n to the line counter at the next newline.
func (lx *lexer) pendingLines(n int) {
	// Insert the skipped line count as extra line feeds right after the
	// current line's newline, keeping line numbers accurate.
	nl := lx.pos
	for nl < len(lx.src) && lx.src[nl] != '\n' {
		nl++
	}
	if nl >= len(lx.src) {
		return
	}
	extra := make([]rune, n)
	for i := range extra {
		extra[i] = '\n'
	}
	lx.src = append(lx.src[:nl+1], append(extra, lx.src[nl+1:]...)...)
}

func (lx *lexer) op() {
	for _, op := range rbOps {
		if lx.hasPrefix(op) {
			lx.pos += len([]rune(op))
			switch op {
			case "(", "[", "{":
				lx.parens = append(lx.parens, []rune(op)[0])
			case ")", "]", "}":
				open := map[string]rune{")": '(', "]": '[', "}": '{'}[op]
				for n := len(lx.parens); n > 0; n-- {
					top := lx.parens[n-1]
					lx.parens = lx.parens[:n-1]
					if top == open {
						break
					}
				}
			}
			lx.emit(token{kind: tOp, s: op})
			return
		}
	}
	lx.fail("unexpected character %q", lx.peek(0))
}

// afterDefKeyword: `def /(other)` (or `def self./`) names the / operator.
func (lx *lexer) afterDefKeyword() bool {
	prev := lx.last()
	if prev == nil {
		return false
	}
	if prev.is(tKw, "def") {
		return true
	}
	if prev.is(tOp, ".") && len(lx.toks) >= 3 && lx.toks[len(lx.toks)-3].is(tKw, "def") {
		return true
	}
	return false
}

func hasCode(parts []strPart) bool {
	for _, p := range parts {
		if p.isCode {
			return true
		}
	}
	return false
}

// splitWords splits %W[a#{b}c d] into words, each a list of string parts.
func splitWords(parts []strPart) [][]strPart {
	var words [][]strPart
	var cur []strPart
	var lit strings.Builder
	flushLit := func() {
		if lit.Len() > 0 {
			cur = append(cur, strPart{lit: lit.String()})
			lit.Reset()
		}
	}
	flushWord := func() {
		flushLit()
		if len(cur) > 0 {
			words = append(words, cur)
			cur = nil
		}
	}
	for _, p := range parts {
		if p.isCode {
			flushLit()
			cur = append(cur, p)
			continue
		}
		for _, r := range p.lit {
			if unicode.IsSpace(r) {
				flushWord()
			} else {
				lit.WriteRune(r)
			}
		}
	}
	flushWord()
	return words
}

// trackBlock: a do...end block inside ( ) or [ ] has statements on lines of
// their own, so newlines count again until its end.
func (lx *lexer) trackBlock(kw string) {
	n := len(lx.parens)
	if n == 0 {
		return
	}
	top := lx.parens[n-1]
	inBlock := top == 'd' || top == 'k'
	// an if/case/begin... expression inside ( ) or [ ] has lines of its own too
	opens := inBlock || top == '(' || top == '['
	switch kw {
	case "do":
		lx.parens = append(lx.parens, 'd')
	case "end":
		if inBlock {
			lx.parens = lx.parens[:n-1]
		}
	case "def", "class", "module", "begin", "case", "for":
		if opens {
			lx.parens = append(lx.parens, 'k')
		}
	case "if", "unless", "while", "until":
		if opens && !lx.valueEnded() { // not a modifier
			lx.parens = append(lx.parens, 'k')
		}
	}
}

func isHex(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F'
}

func hexVal(r rune) int {
	switch {
	case r >= '0' && r <= '9':
		return int(r - '0')
	case r >= 'a' && r <= 'f':
		return int(r-'a') + 10
	}
	return int(r-'A') + 10
}
