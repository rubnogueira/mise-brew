package cli

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// rbEditor is a source-preserving editor for formula and cask files: the
// parts of Utils::AST (FormulaAST, CaskAST with RuboCop's TreeRewriter) that
// `brew bump-formula-pr`, `bump-cask-pr` and friends use. It finds stanzas
// (DSL calls and their do…end blocks) by a string-, comment- and
// heredoc-aware scan of the RuboCop-formatted source and records edits as
// byte-range replacements applied by process.

type rbStanza struct {
	name             string
	start, end       int // the call's source range (end exclusive, before any trailing comment)
	line, lastLine   int
	column           int
	block            bool // `name … do … end`
	isDef            bool
	defName          string
	headEnd          int // end of the call head (before ` do`)
	body             []*rbStanza
	bodyStart, bodyE int
}

type rbComment struct {
	start, end, line, column int
}

type rbEdit struct {
	start, end int
	text       string
	seq        int
}

type rbEditor struct {
	src      string
	code     []bool // byte is code (not in a string, comment or heredoc)
	lineOff  []int
	children []*rbStanza // the class (or cask block) body
	comments []rbComment
	edits    []rbEdit
}

var rbWordRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*[?!]?`)

func newRbEditor(src string) *rbEditor {
	e := &rbEditor{src: src}
	e.scan()
	e.lineOff = []int{0}
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			e.lineOff = append(e.lineOff, i+1)
		}
	}
	// the body of the outermost `class … < Formula` / `cask "…" do` block
	for i := range e.lineOff {
		l := e.lineText(i)
		if regexp.MustCompile(`^cask\s+["'].*\bdo\s*$`).MatchString(e.codeOfLine(i)) {
			e.children, _ = e.parseBody(i+1, indentOf(l)+2)
			break
		}
	}
	if e.children == nil {
		// FormulaAST: the only class, or the one whose superclass is Formula
		var classes []int
		formula := -1
		for i := range e.lineOff {
			l := e.lineText(i)
			if indentOf(l) != 0 || !strings.HasPrefix(l, "class ") {
				continue
			}
			classes = append(classes, i)
			if regexp.MustCompile(`^class\s+\S+\s*<\s*Formula\b`).MatchString(l) {
				formula = i
			}
		}
		if len(classes) == 1 {
			formula = classes[0]
		}
		if formula >= 0 {
			e.children, _ = e.parseBody(formula+1, 2)
		}
	}
	return e
}

func indentOf(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }

func (e *rbEditor) lineText(i int) string {
	end := len(e.src)
	if i+1 < len(e.lineOff) {
		end = e.lineOff[i+1] - 1
	}
	if e.lineOff[i] > end {
		return ""
	}
	return e.src[e.lineOff[i]:end]
}

// codeOfLine is the line with strings blanked and comments removed.
func (e *rbEditor) codeOfLine(i int) string {
	end := len(e.src)
	if i+1 < len(e.lineOff) {
		end = e.lineOff[i+1] - 1
	}
	var b strings.Builder
	for p := e.lineOff[i]; p < end; p++ {
		if e.code[p] {
			b.WriteByte(e.src[p])
		} else if e.inComment(p) {
			break
		} else {
			b.WriteByte('_')
		}
	}
	return strings.TrimRight(b.String(), " ")
}

func (e *rbEditor) inComment(p int) bool {
	for _, c := range e.comments {
		if p >= c.start && p < c.end {
			return true
		}
	}
	return false
}

// scan marks code bytes and collects comments.
func (e *rbEditor) scan() {
	s := e.src
	e.code = make([]bool, len(s))
	var heredocs []string // terminators pending at the end of this line
	i, line := 0, 0
	lineStart := true
	prevSig := byte('\n')
	for i < len(s) {
		c := s[i]
		if lineStart && len(heredocs) > 0 {
			// skip heredoc bodies
			for len(heredocs) > 0 && i < len(s) {
				j := strings.IndexByte(s[i:], '\n')
				end := len(s)
				if j >= 0 {
					end = i + j
				}
				if strings.TrimSpace(s[i:end]) == heredocs[0] {
					heredocs = heredocs[1:]
				}
				i = end + 1
				line++
			}
			continue
		}
		lineStart = false
		switch {
		case c == '\n':
			e.code[i] = true
			i++
			line++
			lineStart = true
			prevSig = '\n'
			continue
		case c == '#':
			j := strings.IndexByte(s[i:], '\n')
			end := len(s)
			if j >= 0 {
				end = i + j
			}
			col := i - strings.LastIndexByte(s[:i], '\n') - 1
			e.comments = append(e.comments, rbComment{i, end, line, col})
			i = end
			continue
		case c == '"' || c == '\'' || c == '`':
			e.code[i] = true
			j := i + 1
			for j < len(s) && s[j] != c {
				if s[j] == '\\' {
					j++
				} else if c == '"' && s[j] == '#' && j+1 < len(s) && s[j+1] == '{' {
					d := 1
					j += 2
					for j < len(s) && d > 0 {
						if s[j] == '{' {
							d++
						} else if s[j] == '}' {
							d--
						}
						if d > 0 {
							j++
						}
					}
				}
				if s[j] == '\n' {
					line++
				}
				j++
			}
			if j < len(s) {
				e.code[j] = true
			}
			i = j + 1
			prevSig = c
			continue
		case c == '<' && i+2 < len(s) && s[i+1] == '<' && (s[i+2] == '~' || s[i+2] == '-' || s[i+2] == '"' || s[i+2] == '\'' || (s[i+2] >= 'A' && s[i+2] <= 'Z')):
			m := regexp.MustCompile(`^<<[~-]?(["']?)([A-Za-z_][A-Za-z0-9_]*)(["']?)`).FindStringSubmatch(s[i:])
			if m != nil {
				heredocs = append(heredocs, m[2])
				for k := 0; k < len(m[0]); k++ {
					e.code[i+k] = true
				}
				i += len(m[0])
				prevSig = 'x'
				continue
			}
		case c == '%' && i+2 < len(s) && strings.IndexByte("wWiIqQr", s[i+1]) >= 0 && strings.IndexByte("[({<|!/", s[i+2]) >= 0:
			open := s[i+2]
			close := map[byte]byte{'[': ']', '(': ')', '{': '}', '<': '>'}[open]
			if close == 0 {
				close = open
			}
			e.code[i] = true
			j := i + 3
			d := 1
			for j < len(s) && d > 0 {
				if s[j] == '\\' {
					j += 2
					continue
				}
				if s[j] == close {
					d--
				} else if s[j] == open && open != close {
					d++
				}
				if s[j] == '\n' {
					line++
				}
				if d > 0 {
					j++
				}
			}
			if j < len(s) {
				e.code[j] = true
			}
			i = j + 1
			prevSig = ']'
			continue
		case c == '/' && strings.IndexByte("(,=~!|&{[\n", prevSig) >= 0:
			e.code[i] = true
			j := i + 1
			for j < len(s) && s[j] != '/' && s[j] != '\n' {
				if s[j] == '\\' {
					j++
				}
				j++
			}
			if j < len(s) {
				e.code[j] = true
			}
			i = j + 1
			prevSig = '/'
			continue
		}
		e.code[i] = true
		if c != ' ' && c != '\t' {
			prevSig = c
		}
		i++
	}
}

var rbOpenerRe = regexp.MustCompile(`(?:\bdo|\bdo\s*\|[^|]*\|)\s*$`)
var rbKeywordOpenerRe = regexp.MustCompile(`^(?:def|class|module|if|unless|case|while|until|begin)\b`)
var rbEndlessDefRe = regexp.MustCompile(`^def\s+\S+(?:\([^)]*\))?\s*=`)

func (e *rbEditor) opensBlock(code string) bool {
	t := strings.TrimSpace(code)
	if rbOpenerRe.MatchString(t) {
		return true
	}
	if rbKeywordOpenerRe.MatchString(t) && !rbEndlessDefRe.MatchString(t) {
		return true
	}
	// `x = if …` / `x = case …`
	return regexp.MustCompile(`=\s*(?:if|unless|case|begin)\b`).MatchString(t)
}

func isEndLine(code string) bool {
	t := strings.TrimSpace(code)
	return t == "end" || strings.HasPrefix(t, "end.") || strings.HasPrefix(t, "end)") || strings.HasPrefix(t, "end ")
}

// lineCodeEnd is the byte offset just after the line's last code character.
func (e *rbEditor) lineCodeEnd(i int) int {
	end := len(e.src)
	if i+1 < len(e.lineOff) {
		end = e.lineOff[i+1] - 1
	}
	last := e.lineOff[i]
	for p := e.lineOff[i]; p < end; p++ {
		if e.inComment(p) {
			break
		}
		if e.src[p] != ' ' && e.src[p] != '\t' {
			last = p + 1
		}
	}
	return last
}

func bracketDelta(code string) int {
	d := 0
	for _, r := range code {
		switch r {
		case '(', '[', '{':
			d++
		case ')', ']', '}':
			d--
		}
	}
	return d
}

// parseBody parses statements at indent until the closing `end`.
func (e *rbEditor) parseBody(i, indent int) ([]*rbStanza, int) {
	var out []*rbStanza
	n := len(e.lineOff)
	for i < n {
		code := e.codeOfLine(i)
		t := strings.TrimSpace(code)
		if t == "" {
			i++
			continue
		}
		if isEndLine(code) || t == "}" || strings.HasPrefix(t, "else") || strings.HasPrefix(t, "elsif") ||
			strings.HasPrefix(t, "when ") || strings.HasPrefix(t, "rescue") || strings.HasPrefix(t, "ensure") {
			return out, i
		}
		st := &rbStanza{line: i, column: indentOf(e.lineText(i))}
		st.start = e.lineOff[i] + st.column
		st.name = rbWordRe.FindString(t)
		// only receiver-less calls are stanzas: not `x = …`, `x.y …`, `x += …`
		if rest := strings.TrimLeft(t[len(st.name):], " "); st.name != "" && (strings.HasPrefix(rest, ".") ||
			strings.HasPrefix(rest, "::") || strings.HasPrefix(rest, "[") ||
			regexp.MustCompile(`^(?:[-+*/|&]|\|\||&&|<<)?=(?:[^=~>]|$)`).MatchString(rest)) {
			st.name = ""
		}
		if strings.HasPrefix(t, "def ") {
			st.isDef = true
			st.name = "def"
			st.defName = rbWordRe.FindString(strings.TrimPrefix(strings.TrimLeft(t[4:], " "), "self."))
		}
		if e.opensBlock(code) {
			st.block = rbOpenerRe.MatchString(t)
			if st.block {
				m := regexp.MustCompile(`\s*\bdo(\s*\|[^|]*\|)?\s*$`).FindStringIndex(code)
				st.headEnd = e.lineOff[i] + m[0]
			}
			body, j := e.parseBody(i+1, st.column+2)
			// skip `else`/`when` sections of if/case
			for j < n && !isEndLine(e.codeOfLine(j)) {
				var more []*rbStanza
				more, j = e.parseBody(j+1, st.column+2)
				body = append(body, more...)
			}
			st.body = body
			st.bodyStart = e.lineOff[min(i+1, n-1)]
			if j >= n {
				j = n - 1
			}
			st.bodyE = e.lineOff[j]
			st.lastLine = j
			st.end = e.lineCodeEnd(j)
			out = append(out, st)
			i = j + 1
			continue
		}
		// a simple statement, possibly continued over several lines
		j := i
		depth := bracketDelta(code)
		for j+1 < n {
			c := strings.TrimRight(e.codeOfLine(j), " ")
			if depth > 0 || strings.HasSuffix(c, ",") || strings.HasSuffix(c, "\\") || strings.HasSuffix(c, "||") ||
				strings.HasSuffix(c, "&&") || strings.HasSuffix(c, "+") || strings.HasSuffix(c, "=") {
				j++
				depth += bracketDelta(e.codeOfLine(j))
				continue
			}
			// heredoc bodies belong to the statement
			if e.lineHasHeredoc(j) {
				// the body and terminator lines are not code
				for j+1 < n && e.lineOff[j+1] < len(e.src) && !e.code[e.lineOff[j+1]] {
					j++
				}
			}
			break
		}
		st.lastLine = j
		st.end = e.lineCodeEnd(j)
		if e.lineHasHeredoc(i) && j > i {
			st.end = e.lineCodeEnd(i)
		}
		st.headEnd = st.end
		out = append(out, st)
		i = j + 1
	}
	return out, i
}

func (e *rbEditor) lineHasHeredoc(i int) bool {
	return regexp.MustCompile(`<<[~-]?["']?[A-Za-z_]`).MatchString(e.codeOfLine(i))
}

func (e *rbEditor) text(s *rbStanza) string { return e.src[s.start:s.end] }

func matchingStanzas(list []*rbStanza, name string, block *bool) []*rbStanza {
	var out []*rbStanza
	for _, s := range list {
		if s.name == name && (block == nil || s.block == *block) {
			out = append(out, s)
		}
	}
	return out
}

var (
	rbTrue  = true
	rbFalse = false
)

func (e *rbEditor) stanza(name string, block *bool) *rbStanza {
	if l := matchingStanzas(e.children, name, block); len(l) > 0 {
		return l[0]
	}
	return nil
}

// stableChildren is FormulaAST#stable_children.
func (e *rbEditor) stableChildren() []*rbStanza {
	if s := e.stanza("stable", &rbTrue); s != nil {
		return s.body
	}
	return e.children
}

func (e *rbEditor) stableStanza(name string) (*rbStanza, error) {
	if l := matchingStanzas(e.stableChildren(), name, nil); len(l) > 0 {
		return l[0], nil
	}
	return nil, fmt.Errorf("Could not find '%s' stanza!", name)
}

func (e *rbEditor) stableStanzaExists(name string) bool {
	return len(matchingStanzas(e.stableChildren(), name, nil)) > 0
}

// resource is FormulaAST#resource.
func (e *rbEditor) resource(name string) (*rbStanza, error) {
	list := e.children
	if e.stanza("stable", &rbTrue) != nil {
		list = append(append([]*rbStanza{}, e.stableChildren()...), e.children...)
	}
	for _, s := range matchingStanzas(list, "resource", &rbTrue) {
		if v, _, _, ok := e.firstArgument(s); ok && v == name {
			return s, nil
		}
	}
	return nil, fmt.Errorf("Could not find resource '%s' block!", name)
}

// literalAt parses the Ruby literal starting at p: its value, its range and
// whether it is a literal.
func (e *rbEditor) literalAt(p int) (string, int, int, bool) {
	s := e.src
	if p >= len(s) {
		return "", p, p, false
	}
	switch c := s[p]; {
	case c == '"' || c == '\'':
		j := p + 1
		var b strings.Builder
		interpolated := false
		// the closing quote is the next code byte (the scan skipped
		// interpolations, which may hold quotes of their own)
		for j < len(s) && !(s[j] == c && e.code[j]) {
			if c == '"' && s[j] == '#' && j+1 < len(s) && s[j+1] == '{' {
				interpolated = true
			}
			if s[j] == '\\' && j+1 < len(s) {
				b.WriteByte(s[j+1])
				j += 2
				continue
			}
			b.WriteByte(s[j])
			j++
		}
		return b.String(), p, j + 1, !interpolated // a dstr is not a literal
	case c == ':':
		m := rbWordRe.FindString(s[p+1:])
		return ":" + m, p, p + 1 + len(m), m != ""
	case c >= '0' && c <= '9':
		m := regexp.MustCompile(`^[0-9][0-9_.]*`).FindString(s[p:])
		return m, p, p + len(m), true
	}
	// some other expression: up to the next top-level `,` or `)` or the end
	j, d := p, 0
	for j < len(s) && s[j] != '\n' {
		if e.code[j] {
			switch s[j] {
			case '(', '[', '{':
				d++
			case ')', ']', '}':
				if d == 0 {
					return strings.TrimSpace(s[p:j]), p, j, false
				}
				d--
			case ',':
				if d == 0 {
					return strings.TrimSpace(s[p:j]), p, j, false
				}
			}
		}
		j++
	}
	return strings.TrimSpace(s[p:j]), p, j, false
}

// firstArgument is the stanza's first argument.
func (e *rbEditor) firstArgument(st *rbStanza) (string, int, int, bool) {
	p := st.start + len(st.name)
	for p < st.headEnd && (e.src[p] == ' ' || e.src[p] == '(') {
		p++
	}
	if p >= st.headEnd {
		return "", p, p, false
	}
	return e.literalAt(p)
}

// hashValue finds `key: value` (or `key => value`) in the stanza's arguments.
func (e *rbEditor) hashValue(st *rbStanza, key string) (string, int, int, bool) {
	re := regexp.MustCompile(`(?:\b` + regexp.QuoteMeta(key) + `:|:` + regexp.QuoteMeta(key) + `\s*=>)\s*`)
	head := e.src[st.start:st.headEnd]
	for _, m := range re.FindAllStringIndex(head, -1) {
		if !e.code[st.start+m[0]] {
			continue
		}
		return e.literalAt(st.start + m[1])
	}
	return "", 0, 0, false
}

func (e *rbEditor) replace(start, end int, text string) {
	e.edits = append(e.edits, rbEdit{start, end, text, len(e.edits)})
}

func (e *rbEditor) replaceStanzaValue(st *rbStanza, value string) error {
	_, s, en, _ := e.firstArgument(st)
	if s == en {
		return fmt.Errorf("Could not find '%s' stanza value!", st.name)
	}
	e.replace(s, en, rubyInspect(value))
	return nil
}

func (e *rbEditor) replaceStanzaHashValue(st *rbStanza, key, value string) error {
	_, s, en, _ := e.hashValue(st, key)
	if s == en {
		return fmt.Errorf("Could not find '%s' value in '%s' stanza!", key, st.name)
	}
	e.replace(s, en, rubyInspect(value))
	return nil
}

func (e *rbEditor) replaceStableStanzaValue(name, value string) error {
	st, err := e.stableStanza(name)
	if err != nil {
		return err
	}
	return e.replaceStanzaValue(st, value)
}

func (e *rbEditor) replaceStableStanzaHashValue(name, key, value string) error {
	st, err := e.stableStanza(name)
	if err != nil {
		return err
	}
	return e.replaceStanzaHashValue(st, key, value)
}

// removalRange is FormulaAST#stanza_removal_range.
func (e *rbEditor) removalRange(st *rbStanza, leadingComments bool) (int, int) {
	start, end, col := st.start, st.end, st.column
	if leadingComments {
		for k := len(e.comments) - 1; k >= 0; k-- {
			c := e.comments[k]
			lineOfStart := e.lineOf(start)
			if c.line != lineOfStart-1 || c.column != col {
				continue
			}
			start = c.start
		}
	}
	if end < len(e.src) && strings.TrimRight(e.src[end:end+1], "\n") == "" {
		end++
		lineBegin := start - col
		if lineBegin >= 0 && strings.TrimSpace(e.src[lineBegin:start]) == "" {
			start = lineBegin
			if start >= 2 && strings.TrimRight(e.src[start-2:start], "\n") == "" {
				start--
			}
		}
	}
	return start, end
}

func (e *rbEditor) lineOf(p int) int {
	return sort.Search(len(e.lineOff), func(i int) bool { return e.lineOff[i] > p }) - 1
}

func (e *rbEditor) removeStanzaNode(st *rbStanza, leadingComments bool) {
	s, en := e.removalRange(st, leadingComments)
	e.replace(s, en, "")
}

func (e *rbEditor) removeStanza(name string) error {
	st := e.stanza(name, nil)
	if st == nil {
		return fmt.Errorf("Could not find '%s' stanza!", name)
	}
	e.removeStanzaNode(st, false)
	return nil
}

func (e *rbEditor) removeStableStanza(name string) error {
	st, err := e.stableStanza(name)
	if err != nil {
		return err
	}
	e.removeStanzaNode(st, false)
	return nil
}

func (e *rbEditor) removeStableStanzas(name string) error {
	l := matchingStanzas(e.stableChildren(), name, nil)
	if len(l) == 0 {
		return fmt.Errorf("Could not find '%s' stanza!", name)
	}
	for _, st := range l {
		e.removeStanzaNode(st, false)
	}
	return nil
}

// stanzaText is Utils::AST.stanza_text for a `name "value"` stanza (or raw
// text that is already a stanza).
func stanzaText(name, text string, indent int) string {
	if !regexp.MustCompile(`\A\n* +`).MatchString(text) {
		text = regexp.MustCompile(`(?m)^(.)`).ReplaceAllString(text, strings.Repeat(" ", indent)+"$1")
	}
	return text
}

// addStanzasAfter is FormulaAST#add_stanzas_after; stanzas are full stanza
// texts (e.g. `mirror "…"`).
func (e *rbEditor) addStanzasAfter(after string, stanzas []string, parent *rbStanza) error {
	if len(stanzas) == 0 {
		return nil
	}
	list := e.children
	if parent != nil {
		list = parent.body
	}
	l := matchingStanzas(list, after, nil)
	if len(l) == 0 {
		return fmt.Errorf("Could not find '%s' stanza!", after)
	}
	prev := l[len(l)-1]
	pos, lastLine := prev.end, prev.lastLine
	for _, c := range e.comments {
		switch c.line - lastLine {
		case 0:
			if c.end > pos {
				pos, lastLine = c.end, c.line
			}
		case 1:
			pos, lastLine = c.end, c.line
		}
	}
	var b strings.Builder
	for _, s := range stanzas {
		b.WriteString("\n" + stanzaText("", s, prev.column))
	}
	e.replace(pos, pos, b.String())
	return nil
}

func (e *rbEditor) addStableStanzasAfter(after string, stanzas []string) error {
	return e.addStanzasAfter(after, stanzas, e.stanza("stable", &rbTrue))
}

func (e *rbEditor) resourceStanza(resource, name string, old *string) (*rbStanza, error) {
	r, err := e.resource(resource)
	if err != nil {
		return nil, err
	}
	for _, st := range matchingStanzas(r.body, name, nil) {
		if old == nil {
			return st, nil
		}
		if v, _, _, ok := e.firstArgument(st); ok && v == *old {
			return st, nil
		}
	}
	return nil, fmt.Errorf("Could not find '%s' stanza in resource '%s'!", name, resource)
}

func (e *rbEditor) replaceResourceStanzaValue(resource, name, value string, old *string) error {
	st, err := e.resourceStanza(resource, name, old)
	if err != nil {
		return err
	}
	return e.replaceStanzaValue(st, value)
}

func (e *rbEditor) replaceResourceStanzaHashValue(resource, name, key, value string) error {
	st, err := e.resourceStanza(resource, name, nil)
	if err != nil {
		return err
	}
	return e.replaceStanzaHashValue(st, key, value)
}

func (e *rbEditor) resourceStanzaExists(resource, name string) bool {
	r, err := e.resource(resource)
	return err == nil && len(matchingStanzas(r.body, name, nil)) > 0
}

// containsCall is FormulaAST#contains_call?.
func (e *rbEditor) containsCall(name string) bool {
	var walk func([]*rbStanza) bool
	walk = func(l []*rbStanza) bool {
		for _, s := range l {
			if s.name == name || walk(s.body) {
				return true
			}
		}
		return false
	}
	return walk(e.children)
}

// process applies the edits (TreeRewriter#process).
func (e *rbEditor) process() string {
	edits := append([]rbEdit{}, e.edits...)
	sort.SliceStable(edits, func(i, j int) bool {
		if edits[i].start != edits[j].start {
			return edits[i].start > edits[j].start
		}
		return edits[i].seq > edits[j].seq
	})
	s := e.src
	for _, ed := range edits {
		s = s[:ed.start] + ed.text + s[ed.end:]
	}
	return s
}

type rbComponent struct{ name, kind string } // kind: method_call, block_call, method_definition

var formulaComponentPrecedence = func() [][]rbComponent {
	mc := func(n string) []rbComponent { return []rbComponent{{n, "method_call"}} }
	bc := func(n string) []rbComponent { return []rbComponent{{n, "block_call"}} }
	md := func(n string) []rbComponent { return []rbComponent{{n, "method_definition"}} }
	l := [][]rbComponent{mc("include"), mc("desc"), mc("homepage"), mc("url"), mc("mirror"), mc("version"), mc("sha256"),
		mc("license"), mc("revision"), mc("version_scheme"), mc("compatibility_version"), mc("head"), bc("stable"),
		bc("livecheck"), mc("no_autobump!"), bc("bottle"), bc("pour_bottle?"), bc("head"), mc("bottle"), mc("keg_only"),
		mc("option"), mc("deprecated_option"), mc("deprecate!"), mc("disable!"), mc("depends_on"), mc("uses_from_macos"),
		bc("on_macos")}
	for _, v := range []string{"tahoe", "sequoia", "sonoma", "ventura", "monterey", "big_sur", "catalina", "mojave",
		"high_sierra", "sierra", "el_capitan"} {
		l = append(l, bc("on_"+v))
	}
	l = append(l, bc("on_system"), bc("on_linux"), bc("on_arm"), bc("on_intel"), mc("conflicts_with"), mc("preserve_rpath"),
		mc("skip_clean"), mc("cxxstdlib_check"), mc("link_overwrite"),
		[]rbComponent{{"fails_with", "method_call"}, {"fails_with", "block_call"}}, mc("pypi_packages"), bc("resource"),
		[]rbComponent{{"patch", "method_call"}, {"patch", "block_call"}}, mc("needs"), mc("allow_network_access!"),
		mc("deny_network_access!"), md("install"), bc("post_install_steps"), md("post_install"), md("caveats"),
		[]rbComponent{{"plist_options", "method_call"}, {"plist", "method_definition"}}, bc("test"))
	return l
}()

func (s *rbStanza) matchesComponent(c rbComponent) bool {
	switch c.kind {
	case "method_definition":
		return s.isDef && s.defName == c.name
	case "block_call":
		return !s.isDef && s.block && s.name == c.name
	}
	return !s.isDef && !s.block && s.name == c.name
}

// componentBeforeTarget is formula_component_before_target?.
func (s *rbStanza) componentBeforeTarget(target rbComponent) bool {
	for _, group := range formulaComponentPrecedence {
		for _, c := range group {
			if c.name == target.name && (target.kind == "" || c.kind == target.kind) {
				return false
			}
		}
		for _, c := range group {
			if s.matchesComponent(c) {
				return true
			}
		}
	}
	return false
}

// addStanza is FormulaAST#add_stanza (value is the stanza's value literal).
func (e *rbEditor) addStanza(name, valueLiteral, kind string) {
	if len(e.children) == 0 {
		return
	}
	target := rbComponent{name, kind}
	prev := e.children[0]
	if len(e.children) > 1 {
		for _, cur := range e.children[1:] {
			if !cur.componentBeforeTarget(target) {
				break
			}
			prev = cur
		}
	}
	pos, first, last := prev.end, prev.line, prev.lastLine
	if !prev.block && !prev.isDef {
		first = prev.lastLine // the last argument's line
	}
	// the anchor moves to each comment it reaches, so consecutive comment
	// lines are followed
	for _, c := range e.comments {
		switch c.line - first {
		case 0:
			if c.line > last || c.end > pos {
				pos, first, last = c.end, c.line, c.line
			}
		case 1:
			pos, first, last = c.end, c.line, c.line
		}
	}
	e.replace(pos, pos, "\n"+stanzaText(name, name+" "+valueLiteral, 2))
}

// replaceStanza is FormulaAST#replace_stanza.
func (e *rbEditor) replaceStanza(name, valueLiteral string) error {
	st := e.stanza(name, nil)
	if st == nil {
		return fmt.Errorf("Could not find '%s' stanza!", name)
	}
	e.replace(st.start, st.end, name+" "+valueLiteral)
	return nil
}
