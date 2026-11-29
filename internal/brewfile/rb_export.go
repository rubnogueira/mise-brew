package brewfile

import "fmt"

// Ruby-typed results, for test/homebrew, which runs Homebrew's own specs
// against mise-brew and so needs entries exactly as Bundle::Dsl holds them
// (symbols stay symbols, hashes keep their key types and order).

// SetPlatform makes OS.mac?, OS.linux? and Hardware::CPU evaluate as on
// goos/goarch, so results can be compared with Homebrew on another platform.
func SetPlatform(goos, goarch string) { hostOS, hostArch = goos, goarch }

// RubySymbol is a Ruby Symbol.
type RubySymbol string

// RubyHash is a Ruby Hash: keys and values in insertion order.
type RubyHash struct{ Keys, Vals []any }

// RubyEntry is a Bundle::Dsl::Entry.
type RubyEntry struct {
	Type    string
	Name    any
	Options RubyHash
}

// RubyError is the exception the Brewfile raised.
type RubyError struct {
	Class, Message string
	Line           int
}

func (e *RubyError) Error() string { return fmt.Sprintf("%s (%s)", e.Message, e.Class) }

// EvalBrewfileRuby evaluates src like EvalBrewfile and returns
// Bundle::Dsl#entries and #cask_arguments. A Brewfile that raises returns a
// *RubyError; one the evaluator can't parse an *UnsupportedSyntaxError.
func EvalBrewfileRuby(src []byte, path string) (entries []RubyEntry, caskArguments RubyHash, incomplete bool, err error) {
	in := newInterp(path, path)
	in.stdout, in.stderr = discard{}, discard{}
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		switch e := r.(type) {
		case *rbError:
			class := e.class
			if class == "" {
				class = "RuntimeError"
			}
			err = &RubyError{Class: class, Message: e.msg, Line: e.line}
		case *rbParseGap:
			err = &UnsupportedSyntaxError{File: e.file, Line: e.err.line, Msg: e.err.msg}
		case *ctlReturn, *rbUnknown:
			entries, caskArguments, incomplete = in.rubyResult()
			incomplete = incomplete || isUnknown(r)
		default:
			err = &UnsupportedSyntaxError{File: path, Msg: fmt.Sprintf("internal error: %v", r)}
		}
	}()
	in.evalSource(string(src), path, newScope(nil, &frame{name: "<main>"}))
	entries, caskArguments, incomplete = in.rubyResult()
	return entries, caskArguments, incomplete, nil
}

func isUnknown(v any) bool { _, ok := v.(*rbUnknown); return ok }

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func (in *rbInterp) rubyResult() ([]RubyEntry, RubyHash, bool) {
	var out []RubyEntry
	for _, e := range in.rubyEntries {
		out = append(out, RubyEntry{Type: e.kind, Name: toRuby(e.name), Options: toRuby(e.opts).(RubyHash)})
	}
	return out, toRuby(in.caskArgsRuby).(RubyHash), in.incomplete
}

func toRuby(v rbValue) any {
	switch x := v.(type) {
	case nil, bool, int64, float64, string:
		return x
	case rbSym:
		return RubySymbol(x)
	case *rbArray:
		out := make([]any, len(x.v))
		for i, e := range x.v {
			out[i] = toRuby(e)
		}
		return out
	case *rbHash:
		h := RubyHash{Keys: []any{}, Vals: []any{}}
		if x == nil {
			return h
		}
		for i, k := range x.keys {
			h.Keys = append(h.Keys, toRuby(k))
			h.Vals = append(h.Vals, toRuby(x.vals[i]))
		}
		return h
	}
	return fmt.Sprintf("#<unsupported %s>", rbInspect(v))
}
