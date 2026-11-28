package brewfile

import (
	"bytes"
	"crypto/x509"
	"debug/macho"
	"encoding/pem"
	"encoding/xml"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Ruby standard libraries formula code uses, for formula_build.rb: YAML,
// REXML (with an XPath subset), OpenSSL::X509::Certificate, URI and
// ruby-macho's MachO.open.

// --- YAML ---------------------------------------------------------------------

// mbYAML is __mb_yaml("load", string, symbolize) → value, or
// __mb_yaml("dump", value) → string.
func (in *rbInterp) mbYAML(args []rbValue, line int) rbValue {
	switch in.toS(args[0]) {
	case "load":
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(in.toS(args[1])), &doc); err != nil {
			in.raise("Psych::SyntaxError", line, "%v", err)
		}
		symbolize := len(args) > 2 && truthy(args[2])
		if len(doc.Content) == 0 {
			return false // Psych: an empty document loads as false
		}
		return in.yamlValue(doc.Content[0], symbolize, map[*yaml.Node]rbValue{}, line)
	case "dump":
		n := in.yamlNode(args[1], line)
		var b bytes.Buffer
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if err := enc.Encode(n); err != nil {
			in.raise("TypeError", line, "%v", err)
		}
		return "---" + map[bool]string{true: "\n", false: " "}[n.Kind == yaml.MappingNode || n.Kind == yaml.SequenceNode] + b.String()
	}
	in.raise("ArgumentError", line, "unknown __mb_yaml operation")
	return nil
}

func (in *rbInterp) yamlValue(n *yaml.Node, symbolize bool, anchors map[*yaml.Node]rbValue, line int) rbValue {
	switch n.Kind {
	case yaml.AliasNode:
		if v, ok := anchors[n.Alias]; ok {
			return v
		}
		return in.yamlValue(n.Alias, symbolize, anchors, line)
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil
		}
		return in.yamlValue(n.Content[0], symbolize, anchors, line)
	case yaml.SequenceNode:
		a := &rbArray{}
		anchors[n] = a
		for _, c := range n.Content {
			a.v = append(a.v, in.yamlValue(c, symbolize, anchors, line))
		}
		return a
	case yaml.MappingNode:
		h := newHash()
		anchors[n] = h
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Tag == "!!merge" { // <<: *defaults
				if m, ok := in.yamlValue(v, symbolize, anchors, line).(*rbHash); ok {
					for j, mk := range m.keys {
						if _, has := h.get(mk); !has {
							h.set(mk, m.vals[j])
						}
					}
				}
				continue
			}
			key := in.yamlValue(k, false, anchors, line)
			if s, ok := key.(string); ok && symbolize {
				key = rbSym(s)
			}
			h.set(key, in.yamlValue(v, symbolize, anchors, line))
		}
		return h
	}
	// a scalar
	if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return n.Value
	}
	switch n.ShortTag() {
	case "!!null":
		return nil
	case "!!bool":
		return strings.EqualFold(n.Value, "true") || strings.EqualFold(n.Value, "yes") || strings.EqualFold(n.Value, "on")
	case "!!int":
		v := strings.ReplaceAll(n.Value, "_", "")
		if i, err := strconv.ParseInt(v, 0, 64); err == nil {
			return i
		}
		if strings.HasPrefix(v, "0o") {
			if i, err := strconv.ParseInt(v[2:], 8, 64); err == nil {
				return i
			}
		}
		return n.Value
	case "!!float":
		switch strings.ToLower(n.Value) {
		case ".inf", "+.inf":
			return math.Inf(1)
		case "-.inf":
			return math.Inf(-1)
		case ".nan":
			return math.NaN()
		}
		if f, err := strconv.ParseFloat(strings.ReplaceAll(n.Value, "_", ""), 64); err == nil {
			return f
		}
	}
	if strings.HasPrefix(n.Value, ":") && len(n.Value) > 1 && !strings.ContainsAny(n.Value, " \t") {
		return rbSym(n.Value[1:]) // Psych loads :name as a Symbol
	}
	return n.Value
}

func (in *rbInterp) yamlNode(v rbValue, line int) *yaml.Node {
	scalar := func(tag, s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: s} }
	switch x := v.(type) {
	case nil:
		return scalar("!!null", "")
	case bool:
		return scalar("!!bool", strconv.FormatBool(x))
	case int64:
		return scalar("!!int", strconv.FormatInt(x, 10))
	case float64:
		return scalar("!!float", formatFloat(x))
	case rbSym:
		return scalar("!!str", ":"+string(x))
	case string:
		n := scalar("!!str", x)
		if strings.Contains(x, "\n") {
			n.Style = yaml.LiteralStyle
		}
		return n
	case *rbArray:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, e := range x.v {
			n.Content = append(n.Content, in.yamlNode(e, line))
		}
		return n
	case *rbHash:
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for i, k := range x.keys {
			n.Content = append(n.Content, in.yamlNode(k, line), in.yamlNode(x.vals[i], line))
		}
		return n
	case *rbUnknown:
		panic(x)
	}
	return scalar("!!str", in.toS(v))
}

// --- REXML --------------------------------------------------------------------

type xmlNode struct {
	text     string // a text node when elem is false
	elem     bool
	prefix   string
	local    string
	space    string // namespace URI
	attrs    []xml.Attr
	children []int64
	parent   int64
}

// mbXML is __mb_xml(op, ...) over a document parsed into a node table:
// "parse" (xml) → document id (whose one child is the root element);
// "name"/"local"/"prefix"/"namespace" (id); "attributes" (id) → hash;
// "text" (id) → the first text child; "texts" (id); "children" (id) →
// element ids; "parent" (id); "xpath" (id, expression, namespaces) →
// [kind, values] where kind is "nodes", "attrs" or "string".
func (in *rbInterp) mbXML(args []rbValue, line int) rbValue {
	if in.xml == nil {
		in.xml = map[int64]*xmlNode{}
	}
	op := in.toS(args[0])
	node := func() *xmlNode {
		id, _ := args[1].(int64)
		n := in.xml[id]
		if n == nil {
			in.raise("ArgumentError", line, "no such XML node")
		}
		return n
	}
	switch op {
	case "parse":
		return in.xmlParse(in.toS(args[1]), line)
	case "name":
		n := node()
		if n.prefix != "" {
			return n.prefix + ":" + n.local
		}
		return n.local
	case "local":
		return node().local
	case "prefix":
		return node().prefix
	case "namespace":
		return node().space
	case "attributes":
		h := newHash()
		for _, a := range node().attrs {
			name := a.Name.Local
			if a.Name.Space != "" {
				name = a.Name.Space + ":" + name
			}
			h.set(name, a.Value)
		}
		return h
	case "text", "texts":
		var texts []rbValue
		for _, c := range node().children {
			if t := in.xml[c]; !t.elem {
				texts = append(texts, t.text)
			}
		}
		if op == "texts" {
			return &rbArray{v: texts}
		}
		if len(texts) == 0 {
			return nil
		}
		return texts[0]
	case "children", "nodes":
		a := &rbArray{}
		for _, c := range node().children {
			if op == "nodes" || in.xml[c].elem {
				a.v = append(a.v, c)
			}
		}
		return a
	case "is_text":
		return !node().elem
	case "parent":
		n := node()
		if n.parent == 0 {
			return nil
		}
		return n.parent
	case "string":
		id, _ := args[1].(int64)
		return in.xmlString(id)
	case "xpath":
		id, _ := args[1].(int64)
		ns := map[string]string{}
		if len(args) > 3 {
			if h, ok := args[3].(*rbHash); ok {
				for i, k := range h.keys {
					ns[in.toS(k)] = in.toS(h.vals[i])
				}
			}
		}
		return in.xpath(id, in.toS(args[2]), ns, line)
	}
	in.raise("ArgumentError", line, "unknown __mb_xml operation %q", op)
	return nil
}

func (in *rbInterp) xmlParse(src string, line int) int64 {
	dec := xml.NewDecoder(strings.NewReader(src))
	dec.Strict = false
	add := func(n *xmlNode) int64 {
		in.nextIO++
		in.xml[in.nextIO] = n
		if n.parent != 0 {
			p := in.xml[n.parent]
			p.children = append(p.children, in.nextIO)
		}
		return in.nextIO
	}
	doc := add(&xmlNode{elem: true})
	cur := doc
	// prefixes in scope, for element names (encoding/xml resolves them to URIs)
	scopes := []map[string]string{{}}
	for {
		tok, err := dec.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			in.raise("REXML::ParseException", line, "%v", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			sc := map[string]string{}
			for _, a := range t.Attr {
				if a.Name.Space == "xmlns" {
					sc[a.Name.Local] = a.Value
				} else if a.Name.Space == "" && a.Name.Local == "xmlns" {
					sc[""] = a.Value
				}
			}
			scopes = append(scopes, sc)
			n := &xmlNode{elem: true, prefix: t.Name.Space, local: t.Name.Local, attrs: t.Attr, parent: cur}
			// RawToken leaves the prefix in Space: resolve it to the URI
			for i := len(scopes) - 1; i >= 0; i-- {
				if u, ok := scopes[i][n.prefix]; ok {
					n.space = u
					break
				}
			}
			cur = add(n)
		case xml.EndElement:
			scopes = scopes[:len(scopes)-1]
			if p := in.xml[cur].parent; p != 0 {
				cur = p
			}
		case xml.CharData:
			s := string(t)
			if cur == doc && strings.TrimSpace(s) == "" {
				continue
			}
			n := in.xml[cur]
			if len(n.children) > 0 {
				if last := in.xml[n.children[len(n.children)-1]]; !last.elem {
					last.text += s
					continue
				}
			}
			add(&xmlNode{text: s, parent: cur})
		}
	}
	return doc
}

func (in *rbInterp) xmlString(id int64) string {
	n := in.xml[id]
	if !n.elem {
		return n.text
	}
	var b strings.Builder
	for _, c := range n.children {
		b.WriteString(in.xmlString(c))
	}
	return b.String()
}

// xpath evaluates the subset of XPath formula code uses: absolute and
// relative location paths of name, prefix:name, *, ., .., text() and @attr
// steps (with //), [n] and [@attr='value'] predicates, and string(...).
func (in *rbInterp) xpath(ctx int64, expr string, ns map[string]string, line int) rbValue {
	expr = strings.TrimSpace(expr)
	if strings.HasPrefix(expr, "string(") && strings.HasSuffix(expr, ")") {
		kind, vals := in.xpathNodes(ctx, expr[len("string("):len(expr)-1], ns, line)
		s := ""
		if len(vals) > 0 {
			if kind == "attrs" {
				s = in.toS(vals[0])
			} else {
				s = in.xmlString(vals[0].(int64))
			}
		}
		return &rbArray{v: []rbValue{"string", &rbArray{v: []rbValue{s}}}}
	}
	kind, vals := in.xpathNodes(ctx, expr, ns, line)
	return &rbArray{v: []rbValue{kind, &rbArray{v: vals}}}
}

func (in *rbInterp) xpathNodes(ctx int64, expr string, ns map[string]string, line int) (string, []rbValue) {
	cur := []int64{ctx}
	if strings.HasPrefix(expr, "/") {
		for in.xml[ctx].parent != 0 {
			ctx = in.xml[ctx].parent
		}
		cur = []int64{ctx}
		expr = expr[1:]
		if strings.HasPrefix(expr, "/") { // //name
			expr = "descendant-or-self::node()/" + expr[1:]
		}
	}
	expr = strings.ReplaceAll(expr, "//", "/descendant-or-self::node()/")
	var steps []string
	depth, start := 0, 0
	for i, r := range expr {
		switch r {
		case '[':
			depth++
		case ']':
			depth--
		case '/':
			if depth == 0 {
				steps = append(steps, expr[start:i])
				start = i + 1
			}
		}
	}
	steps = append(steps, expr[start:])
	descendants := func(id int64) []int64 {
		var out []int64
		var walk func(int64)
		walk = func(id int64) {
			out = append(out, id)
			for _, c := range in.xml[id].children {
				if in.xml[c].elem {
					walk(c)
				}
			}
		}
		walk(id)
		return out
	}
	for si, step := range steps {
		if step == "" {
			continue
		}
		pred := ""
		if i := strings.IndexByte(step, '['); i >= 0 && strings.HasSuffix(step, "]") {
			step, pred = step[:i], step[i+1:len(step)-1]
		}
		var next []int64
		switch {
		case step == "descendant-or-self::node()":
			for _, c := range cur {
				next = append(next, descendants(c)...)
			}
		case step == ".":
			next = cur
		case step == "..":
			for _, c := range cur {
				if p := in.xml[c].parent; p != 0 {
					next = append(next, p)
				}
			}
		case strings.HasPrefix(step, "@"):
			if si != len(steps)-1 {
				in.raise("REXML::ParseException", line, "unsupported XPath %q", expr)
			}
			name := step[1:]
			var vals []rbValue
			for _, c := range cur {
				for _, a := range in.xml[c].attrs {
					full := a.Name.Local
					if a.Name.Space != "" {
						full = a.Name.Space + ":" + full
					}
					if name == "*" || full == name || a.Name.Local == name {
						vals = append(vals, a.Value)
					}
				}
			}
			return "attrs", vals
		case step == "text()":
			var vals []rbValue
			for _, c := range cur {
				for _, t := range in.xml[c].children {
					if !in.xml[t].elem {
						vals = append(vals, t)
					}
				}
			}
			return "nodes", vals
		default:
			prefix, local, hasPrefix := strings.Cut(step, ":")
			if !hasPrefix {
				prefix, local = "", step
			}
			for _, c := range cur {
				var matches []int64
				for _, k := range in.xml[c].children {
					n := in.xml[k]
					if !n.elem {
						continue
					}
					ok := local == "*" || n.local == local
					if ok && hasPrefix {
						if u, known := ns[prefix]; known {
							ok = n.space == u
						} else {
							ok = n.prefix == prefix
						}
					}
					if ok {
						matches = append(matches, k)
					}
				}
				next = append(next, in.xpathFilter(matches, pred, line)...)
			}
			cur = next
			continue
		}
		cur = in.xpathFilter(next, pred, line)
	}
	vals := make([]rbValue, len(cur))
	for i, c := range cur {
		vals[i] = c
	}
	return "nodes", vals
}

func (in *rbInterp) xpathFilter(ids []int64, pred string, line int) []int64 {
	pred = strings.TrimSpace(pred)
	if pred == "" {
		return ids
	}
	if n, err := strconv.Atoi(pred); err == nil {
		if n >= 1 && n <= len(ids) {
			return ids[n-1 : n]
		}
		return nil
	}
	if pred == "last()" {
		if len(ids) == 0 {
			return nil
		}
		return ids[len(ids)-1:]
	}
	if strings.HasPrefix(pred, "@") {
		name, want, eq := strings.Cut(pred[1:], "=")
		name = strings.TrimSpace(name)
		want = strings.Trim(strings.TrimSpace(want), `"'`)
		var out []int64
		for _, id := range ids {
			for _, a := range in.xml[id].attrs {
				if a.Name.Local == name && (!eq || a.Value == want) {
					out = append(out, id)
					break
				}
			}
		}
		return out
	}
	in.raise("REXML::ParseException", line, "unsupported XPath predicate [%s]", pred)
	return nil
}

// --- OpenSSL::X509::Certificate ---------------------------------------------

// mbX509 is __mb_x509("load", pem) → an array of certificate hashes (der,
// pem, spki, subject, issuer, not_before, not_after, serial).
func (in *rbInterp) mbX509(args []rbValue, line int) rbValue {
	rest := []byte(in.toS(args[1]))
	out := &rbArray{}
	if !bytes.Contains(rest, []byte("-----BEGIN")) {
		if _, err := x509.ParseCertificate(rest); err == nil { // DER
			rest = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rest})
		}
	}
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" && block.Type != "TRUSTED CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			in.raise("OpenSSL::X509::CertificateError", line, "%v", err)
		}
		h := newHash()
		h.set("der", string(cert.Raw))
		h.set("pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})))
		h.set("spki", string(cert.RawSubjectPublicKeyInfo))
		h.set("subject", opensslName(cert.Subject.String()))
		h.set("issuer", opensslName(cert.Issuer.String()))
		h.set("not_before", cert.NotBefore.Unix())
		h.set("not_after", cert.NotAfter.Unix())
		h.set("serial", cert.SerialNumber.String())
		out.v = append(out.v, h)
	}
	if len(out.v) == 0 && len(args) > 2 && truthy(args[2]) {
		in.raise("OpenSSL::X509::CertificateError", line, "PEM_read_bio_X509: no start line")
	}
	return out
}

// opensslName is a distinguished name the way OpenSSL::X509::Name#to_s
// prints it (/C=US/O=...), from Go's RFC 2253 form (reversed, comma-joined).
func opensslName(rfc2253 string) string {
	var parts []string
	cur := ""
	for i := 0; i < len(rfc2253); i++ {
		switch c := rfc2253[i]; {
		case c == '\\' && i+1 < len(rfc2253):
			cur += string(rfc2253[i+1])
			i++
		case c == ',' || c == '+':
			parts = append(parts, cur)
			cur = ""
		default:
			cur += string(c)
		}
	}
	if cur != "" {
		parts = append(parts, cur)
	}
	var b strings.Builder
	for i := len(parts) - 1; i >= 0; i-- {
		b.WriteString("/" + parts[i])
	}
	return b.String()
}

// --- URI ----------------------------------------------------------------------

// mbURL is __mb_url(op, ...): "parse" (string) → hash of the parts;
// "escape" (string) → percent-encoded except unreserved characters
// (ERB::Util.url_encode); "form_escape"/"form_unescape" (string) →
// URI.encode_www_form_component and decode; "decode_form" (query) → pairs.
func (in *rbInterp) mbURL(args []rbValue, line int) rbValue {
	s := in.toS(args[1])
	switch in.toS(args[0]) {
	case "parse":
		u, err := url.Parse(strings.TrimRight(s, "\r\n")) // as Ruby's parser, a line's newline is not part of it
		if err != nil {
			in.raise("URI::InvalidURIError", line, "bad URI (is not URI?): %q", s)
		}
		h := newHash()
		h.set("scheme", nilIfEmpty(u.Scheme))
		h.set("host", nilIfEmpty(u.Hostname()))
		port := any(nil)
		if p := u.Port(); p != "" {
			n, _ := strconv.Atoi(p)
			port = int64(n)
		} else if d, ok := map[string]int64{"http": 80, "https": 443, "ftp": 21, "ws": 80, "wss": 443}[u.Scheme]; ok {
			port = d
		}
		h.set("port", port)
		path := u.EscapedPath()
		if u.Opaque != "" {
			path = ""
			h.set("opaque", u.Opaque)
		}
		h.set("path", path)
		if u.RawQuery != "" || u.ForceQuery {
			h.set("query", u.RawQuery)
		} else {
			h.set("query", nil)
		}
		h.set("fragment", nilIfEmpty(u.EscapedFragment()))
		if u.User != nil {
			h.set("userinfo", u.User.String())
			h.set("user", u.User.Username())
			pw, _ := u.User.Password()
			h.set("password", nilIfEmpty(pw))
		}
		return h
	case "join": // (base, reference)
		base, err := url.Parse(s)
		if err != nil {
			in.raise("URI::InvalidURIError", line, "bad URI (is not URI?): %q", s)
		}
		ref, err := url.Parse(in.toS(args[2]))
		if err != nil {
			in.raise("URI::InvalidURIError", line, "bad URI (is not URI?): %q", in.toS(args[2]))
		}
		return base.ResolveReference(ref).String()
	case "http": // (method, url, headers hash, body) → [status, body, headers hash]
		return in.httpRequest(args, line)
	case "escape":
		var b strings.Builder
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
				b.WriteByte(c)
			} else {
				b.WriteString("%" + strings.ToUpper(strconv.FormatInt(int64(c)|0x100, 16)[1:]))
			}
		}
		return b.String()
	case "form_escape":
		return url.QueryEscape(s)
	case "form_unescape", "unescape":
		if in.toS(args[0]) == "unescape" {
			v, err := url.PathUnescape(s)
			if err != nil {
				return s
			}
			return v
		}
		v, err := url.QueryUnescape(s)
		if err != nil {
			in.raise("ArgumentError", line, "invalid %%-encoding (%s)", s)
		}
		return v
	case "decode_form":
		out := &rbArray{}
		for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == '&' || r == ';' }) {
			k, v, _ := strings.Cut(part, "=")
			k, _ = url.QueryUnescape(k)
			v, _ = url.QueryUnescape(v)
			out.v = append(out.v, &rbArray{v: []rbValue{k, v}})
		}
		return out
	}
	in.raise("ArgumentError", line, "unknown __mb_url operation")
	return nil
}

func nilIfEmpty(s string) rbValue {
	if s == "" {
		return nil
	}
	return s
}

// --- MachO.open (ruby-macho) -------------------------------------------------

// mbMachO is __mb_macho(path) → {"fat" => bool, "machos" => [hash...]}
// where each hash has filetype, cputype, cpusubtype, dylib_id,
// linked_dylibs and rpaths.
func (in *rbInterp) mbMachO(args []rbValue, line int) rbValue {
	path := in.resolve(in.toS(args[0]))
	data, err := os.ReadFile(path)
	in.fsErr(line, err)
	out := newHash()
	var files []*macho.File
	if ff, err := macho.NewFatFile(bytes.NewReader(data)); err == nil {
		out.set("fat", true)
		for _, a := range ff.Arches {
			files = append(files, a.File)
		}
	} else if f, err := macho.NewFile(bytes.NewReader(data)); err == nil {
		out.set("fat", false)
		files = append(files, f)
	} else {
		in.raise("MachO::MagicError", line, "%s: unrecognized magic", path)
	}
	list := &rbArray{}
	for _, f := range files {
		h := newHash()
		h.set("filetype", rbSym(map[macho.Type]string{
			1: "object", 2: "execute", 3: "fvmlib", 4: "core", 5: "preload", 6: "dylib",
			7: "dylinker", 8: "bundle", 9: "dylib_stub", 10: "dsym", 11: "kext_bundle",
		}[f.Type]))
		h.set("cputype", rbSym(map[macho.Cpu]string{
			macho.CpuArm64: "arm64", macho.CpuAmd64: "x86_64", macho.Cpu386: "i386", macho.CpuArm: "arm",
			macho.CpuPpc: "ppc", macho.CpuPpc64: "ppc64",
		}[f.Cpu]))
		h.set("cpusubtype", int64(f.SubCpu))
		h.set("magic", int64(f.Magic))
		h.set("flags", int64(f.Flags))
		dylibs, rpaths := &rbArray{}, &rbArray{}
		var id rbValue
		for _, l := range f.Loads {
			raw := l.Raw()
			if len(raw) < 12 {
				continue
			}
			cmd := f.ByteOrder.Uint32(raw[0:4]) &^ 0x80000000
			str := func(off uint32) string {
				if int(off) >= len(raw) {
					return ""
				}
				s := raw[off:]
				if i := bytes.IndexByte(s, 0); i >= 0 {
					s = s[:i]
				}
				return string(s)
			}
			switch cmd {
			case 0xc, 0x18, 0x1f, 0x20, 0x23: // LC_LOAD_DYLIB, _WEAK_, _REEXPORT_, _LAZY_, _UPWARD_
				dylibs.v = append(dylibs.v, str(f.ByteOrder.Uint32(raw[8:12])))
			case 0xd: // LC_ID_DYLIB
				id = str(f.ByteOrder.Uint32(raw[8:12]))
			case 0x1c: // LC_RPATH
				rpaths.v = append(rpaths.v, str(f.ByteOrder.Uint32(raw[8:12])))
			}
		}
		h.set("dylib_id", id)
		h.set("linked_dylibs", dylibs)
		h.set("rpaths", rpaths)
		list.v = append(list.v, h)
	}
	out.set("machos", list)
	return out
}

// httpRequest is Net::HTTP's request: [status, body, headers].
func (in *rbInterp) httpRequest(args []rbValue, line int) rbValue {
	method, target := in.toS(args[1]), in.toS(args[2])
	var body io.Reader
	if len(args) > 4 && args[4] != nil {
		body = strings.NewReader(in.toS(args[4]))
	}
	req, err := http.NewRequest(method, target, body)
	if err != nil {
		in.raise("ArgumentError", line, "%v", err)
	}
	if len(args) > 3 {
		if h, ok := args[3].(*rbHash); ok {
			for i, k := range h.keys {
				req.Header.Set(in.toS(k), in.toS(h.vals[i]))
			}
		}
	}
	limit := 60 * time.Second
	if w := in.waitLimit(); w > 0 && w < limit {
		limit = w
	}
	var resp *http.Response
	var data []byte
	in.blocking(func() {
		resp, err = (&http.Client{Timeout: limit}).Do(req)
		if err == nil {
			data, err = io.ReadAll(resp.Body)
			resp.Body.Close()
		}
	})
	if err != nil {
		in.raise("SocketError", line, "Failed to open TCP connection to %s (%v)", req.URL.Host, err)
	}
	headers := newHash()
	for k, v := range resp.Header {
		headers.set(strings.ToLower(k), strings.Join(v, ", "))
	}
	return &rbArray{v: []rbValue{int64(resp.StatusCode), string(data), headers}}
}
