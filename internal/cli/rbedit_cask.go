package cli

import (
	"fmt"
	"regexp"
	"strings"
)

// Utils::AST::CaskAST on rbEditor. Values are literal values as rbEditor
// reports them: string contents, or ":name" for symbols.

// caskLiteral is Utils::AST.ruby_literal for a value ("…" or :symbol).
func caskLiteral(v string) string {
	if strings.HasPrefix(v, ":") && rbWordRe.MatchString(v[1:]) {
		return v
	}
	return rubyInspect(v)
}

// caskHasFirstArg is `node.first_argument.present?`.
func (e *rbEditor) caskHasFirstArg(st *rbStanza) bool {
	_, s, en, _ := e.firstArgument(st)
	return s != en
}

// literalValue is Utils::AST.literal_value of the first argument.
func (e *rbEditor) literalValue(st *rbStanza) (string, bool) {
	v, _, _, ok := e.firstArgument(st)
	return v, ok
}

// caskAllSends is cask_block.each_node(:send): every receiver-less call, in
// source order, including those inside blocks.
func (e *rbEditor) caskAllSends() []*rbStanza {
	var out []*rbStanza
	var walk func([]*rbStanza)
	walk = func(l []*rbStanza) {
		for _, s := range l {
			if s.name != "" && !s.block && !s.isDef {
				out = append(out, s)
			}
			walk(s.body)
		}
	}
	walk(e.children)
	return out
}

// caskStanzas is CaskAST#stanzas(name, within:).
func (e *rbEditor) caskStanzas(name, within string) []*rbStanza {
	var nodes []*rbStanza
	switch within {
	case "root":
		for _, s := range e.children {
			if !s.block {
				nodes = append(nodes, s)
			}
		}
	case "":
		nodes = e.caskAllSends()
	default:
		for _, b := range e.children {
			if b.block && b.name == within {
				for _, s := range b.body {
					if !s.block {
						nodes = append(nodes, s)
					}
				}
			}
		}
	}
	var out []*rbStanza
	for _, s := range nodes {
		if s.name == name && e.caskHasFirstArg(s) {
			out = append(out, s)
		}
	}
	return out
}

func (e *rbEditor) caskStanzaExists(name, within string) bool {
	return len(e.caskStanzas(name, within)) > 0
}

// caskStanzaAnywhere is CaskAST#stanza_anywhere?.
func (e *rbEditor) caskStanzaAnywhere(name, within string) bool {
	var found bool
	var walk func([]*rbStanza, bool)
	walk = func(l []*rbStanza, inside bool) {
		for _, s := range l {
			if inside && s.name == name && !s.block && e.caskHasFirstArg(s) {
				found = true
			}
			walk(s.body, inside || (s.block && s.name == within))
		}
	}
	walk(e.children, false)
	return found
}

func (e *rbEditor) caskFirstStanzaValue(name, within string) (string, bool) {
	l := e.caskStanzas(name, within)
	if len(l) == 0 {
		return "", false
	}
	return e.literalValue(l[0])
}

func (e *rbEditor) caskReplaceFirstStanzaValue(name, value string) error {
	l := e.caskStanzas(name, "")
	if len(l) == 0 {
		return fmt.Errorf("Could not find '%s' stanza!", name)
	}
	_, s, en, _ := e.firstArgument(l[0])
	e.replace(s, en, caskLiteral(value))
	return nil
}

// hashPairs lists the `key: value` pairs of a stanza's arguments.
func (e *rbEditor) hashPairs(st *rbStanza) [][3]int {
	var out [][3]int
	head := e.src[st.start:st.headEnd]
	re := regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*):\s+|:([A-Za-z_][A-Za-z0-9_]*)\s*=>\s*`)
	for _, m := range re.FindAllStringIndex(head, -1) {
		if !e.code[st.start+m[0]] || m[0] < len(st.name) {
			continue
		}
		_, s, en, _ := e.literalAt(st.start + m[1])
		out = append(out, [3]int{st.start + m[0], s, en})
	}
	return out
}

// caskReplaceStanzaValue is CaskAST#replace_stanza_value: the number of
// values replaced.
func (e *rbEditor) caskReplaceStanzaValue(name, old, nw, within string) int {
	n := 0
	for _, st := range e.caskStanzas(name, within) {
		if v, ok := e.literalValue(st); ok && v == old {
			_, s, en, _ := e.firstArgument(st)
			e.replace(s, en, caskLiteral(nw))
			n++
		}
		for _, p := range e.hashPairs(st) {
			if v, _, _, ok := e.literalAt(p[1]); ok && v == old {
				e.replace(p[1], p[2], caskLiteral(nw))
				n++
			}
		}
	}
	return n
}

// caskReplaceRootStanzaWithArchBlocks is replace_root_stanza_with_arch_blocks.
func (e *rbEditor) caskReplaceRootStanzaWithArchBlocks(name, old string) {
	for _, st := range e.caskStanzas(name, "root") {
		if v, ok := e.literalValue(st); !ok || v != old {
			continue
		}
		ind := strings.Repeat(" ", st.column)
		lit := caskLiteral(old)
		repl := fmt.Sprintf("%son_arm do\n%s  %s %s\n%send\n%son_intel do\n%s  %s %s\n%send\n", ind, ind, name, lit, ind, ind, ind, name, lit, ind)
		start := st.start - st.column
		end := e.lineEndPos(st.end)
		e.replace(start, end, repl)
		return
	}
}

func (e *rbEditor) lineEndPos(p int) int {
	if i := strings.IndexByte(e.src[p:], '\n'); i >= 0 {
		return p + i + 1
	}
	return len(e.src)
}
