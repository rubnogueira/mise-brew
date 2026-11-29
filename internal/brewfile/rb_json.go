package brewfile

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"strconv"
	"strings"
)

// JSON.parse / JSON.generate / JSON.pretty_generate / #to_json, as the json
// standard library does them (object key order is kept).

func (in *rbInterp) jsonParse(src string, symbolize bool, line int) rbValue {
	dec := json.NewDecoder(strings.NewReader(src))
	dec.UseNumber()
	var read func() rbValue
	read = func() rbValue {
		tok, err := dec.Token()
		if err != nil {
			in.raise("JSON::ParserError", line, "unexpected token in JSON: %v", err)
		}
		switch t := tok.(type) {
		case json.Delim:
			switch t {
			case '{':
				h := newHash()
				for dec.More() {
					k, err := dec.Token()
					if err != nil {
						in.raise("JSON::ParserError", line, "%v", err)
					}
					var key rbValue = k.(string)
					if symbolize {
						key = rbSym(k.(string))
					}
					h.set(key, read())
				}
				dec.Token()
				return h
			case '[':
				a := &rbArray{}
				for dec.More() {
					a.v = append(a.v, read())
				}
				dec.Token()
				return a
			}
		case json.Number:
			if n, err := strconv.ParseInt(t.String(), 10, 64); err == nil {
				return n
			}
			f, _ := strconv.ParseFloat(t.String(), 64)
			return f
		case string, bool, nil:
			return t
		}
		in.raise("JSON::ParserError", line, "unexpected token in JSON")
		return nil
	}
	v := read()
	if _, err := dec.Token(); err != io.EOF {
		in.raise("JSON::ParserError", line, "unexpected token after JSON")
	}
	return v
}

func (in *rbInterp) jsonGenerate(v rbValue, pretty bool, line int) string {
	var b bytes.Buffer
	var write func(v rbValue, indent string)
	str := func(s string) {
		var e bytes.Buffer
		enc := json.NewEncoder(&e)
		enc.SetEscapeHTML(false) // Ruby's generator leaves <, > and & alone
		enc.Encode(s)
		b.Write(bytes.TrimSuffix(e.Bytes(), []byte("\n")))
	}
	write = func(v rbValue, indent string) {
		inner := indent + "  "
		switch x := v.(type) {
		case nil:
			b.WriteString("null")
		case bool:
			b.WriteString(strconv.FormatBool(x))
		case int64:
			b.WriteString(strconv.FormatInt(x, 10))
		case float64:
			if math.IsInf(x, 0) || math.IsNaN(x) {
				in.raise("JSON::GeneratorError", line, "%s not allowed in JSON", formatFloat(x))
			}
			b.WriteString(formatFloat(x))
		case string:
			str(x)
		case rbSym:
			str(string(x))
		case *rbArray:
			if len(x.v) == 0 {
				b.WriteString("[]")
				return
			}
			b.WriteString("[")
			for i, e := range x.v {
				if i > 0 {
					b.WriteString(",")
				}
				if pretty {
					b.WriteString("\n" + inner)
				}
				write(e, inner)
			}
			if pretty {
				b.WriteString("\n" + indent)
			}
			b.WriteString("]")
		case *rbHash:
			if len(x.keys) == 0 {
				b.WriteString("{}")
				return
			}
			b.WriteString("{")
			for i, k := range x.keys {
				if i > 0 {
					b.WriteString(",")
				}
				if pretty {
					b.WriteString("\n" + inner)
				}
				str(in.toS(k))
				b.WriteString(":")
				if pretty {
					b.WriteString(" ")
				}
				write(x.vals[i], inner)
			}
			if pretty {
				b.WriteString("\n" + indent)
			}
			b.WriteString("}")
		case *rbUnknown:
			panic(x)
		default:
			str(in.toS(v))
		}
	}
	write(v, "")
	return b.String()
}

func (in *rbInterp) jsonClassMethod(name string, args []rbValue, line int) (rbValue, bool) {
	opt := func(key string) bool {
		if len(args) > 1 {
			if h, ok := args[len(args)-1].(*rbHash); ok {
				v, _ := h.get(rbSym(key))
				return truthy(v)
			}
		}
		return false
	}
	switch name {
	case "parse", "load":
		if len(args) == 0 {
			in.raise("ArgumentError", line, "wrong number of arguments (given 0, expected 1..2)")
		}
		s, ok := args[0].(string)
		if !ok {
			in.raise("TypeError", line, "no implicit conversion of %s into String", className(args[0]))
		}
		return in.jsonParse(s, opt("symbolize_names"), line), true
	case "generate", "dump":
		return in.jsonGenerate(args[0], false, line), true
	case "pretty_generate":
		return in.jsonGenerate(args[0], true, line), true
	}
	return nil, false
}
