package brewfile

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// `brew ruby` and `brew irb`: Ruby code run on mise-brew's interpreter with
// the runtime formula code gets (formula_build.rb: Formula, Pathname, ENV,
// Utils, …) in place of Homebrew's libraries, and brew_irb_helpers'
// String#f/Symbol#f.

const scriptHelpers = `
module MisebrewStringExt
  def f(*args) = Formula[self, *args]
end
module MisebrewSymbolExt
  def f(*args) = Formula[self.to_s, *args]
end
`

// ScriptSession is one interpreter that evaluates code chunk by chunk, keeping
// local variables, methods and classes between them (irb's binding).
type ScriptSession struct {
	in *rbInterp
	sc *scope
}

// NewScriptSession prepares the runtime: o and r as for RunFormula (o.Path
// is the script's name for __FILE__ and messages).
func NewScriptSession(o FormulaOptions, r FormulaRun, argv []string) (s *ScriptSession, err error) {
	if o.Name == "" {
		o.Name = "main"
	}
	in, err := newFormulaInterp(nil, &o, &r)
	if err != nil {
		return nil, err
	}
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("runtime: %v", rec)
		}
	}()
	args := &rbArray{}
	for _, a := range argv {
		args.v = append(args.v, a)
	}
	in.consts["ARGV"] = args
	in.gvars["$0"] = o.Path
	in.stderr = r.Stderr
	sc := newScope(nil, &frame{name: "<main>"})
	in.evalBody(preludeBody, sc)
	in.evalBody(buildPreludeBody, sc)
	in.evalSource(scriptHelpers, "brew_irb_helpers.rb", sc)
	in.strictGaps = true
	return &ScriptSession{in: in, sc: sc}, nil
}

// Exit is a script's `exit`/`abort` (or an uncaught exception's status 1).
type Exit struct{ Status int }

func (e *Exit) Error() string { return fmt.Sprintf("exit %d", e.Status) }

// ScriptError is an exception the code didn't rescue.
type ScriptError struct {
	Class, Msg, File string
	Line             int
}

// Error is Ruby's report of an uncaught exception.
func (e *ScriptError) Error() string {
	return fmt.Sprintf("%s:%d:in '<main>': %s (%s)", e.File, e.Line, e.Msg, e.Class)
}

// Eval evaluates code (from file, starting at line firstLine) and returns its
// value's inspect.
func (s *ScriptSession) Eval(code, file string, firstLine int) (result string, err error) {
	in := s.in
	defer func() {
		if rec := recover(); rec != nil {
			switch e := rec.(type) {
			case *rbError:
				if e.class == "SystemExit" {
					err = &Exit{Status: e.status}
					return
				}
				err = &ScriptError{Class: e.class, Msg: e.msg, File: file, Line: e.line}
			case *rbParseGap:
				err = &ScriptError{Class: "SyntaxError", Msg: e.err.msg, File: file, Line: e.err.line}
			case *rbUnknown:
				err = &ScriptError{Class: "NotImplementedError", Msg: "mise-brew can't run " + e.what, File: file, Line: firstLine}
			default:
				err = fmt.Errorf("internal error: %v", rec)
			}
		}
	}()
	body, perr := parseRuby(code, firstLine)
	if perr != nil {
		var se *rbSyntaxError
		if errors.As(perr, &se) {
			return "", &ScriptError{Class: "SyntaxError", Msg: se.msg, File: file, Line: se.line}
		}
		return "", perr
	}
	saved := in.file
	in.file = file
	defer func() { in.file = saved }()
	v := in.evalBody(body, s.sc)
	return in.toS(in.call(v, "inspect", nil, nil, firstLine)), nil
}

// Close runs at_exit blocks and stops what the code left running.
func (s *ScriptSession) Close() {
	in := s.in
	for i := len(in.atExit) - 1; i >= 0; i-- {
		func() {
			defer func() { _ = recover() }()
			in.callProc(in.atExit[i], nil, nil)
		}()
	}
	in.atExit = nil
	in.reapProcs()
	in.stopThreads()
}

// Incomplete reports whether code stops in the middle of an expression (irb
// then reads another line).
func Incomplete(code string) bool {
	_, err := parseRuby(code, 1)
	var se *rbSyntaxError
	if !errors.As(err, &se) {
		return false
	}
	return strings.Contains(se.msg, "end-of-input") || strings.Contains(se.msg, "unterminated")
}

// RunScript is `brew ruby`: the script's exit status, after printing an
// uncaught exception as Ruby does.
func RunScript(code, file string, argv []string, o FormulaOptions, r FormulaRun) int {
	if r.Stderr == nil {
		r.Stderr = os.Stderr
	}
	o.Path = file
	s, err := NewScriptSession(o, r, argv)
	if err != nil {
		fmt.Fprintln(r.Stderr, err)
		return 1
	}
	defer s.Close()
	_, err = s.Eval(code, file, 1)
	var ex *Exit
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ex):
		return ex.Status
	}
	fmt.Fprintln(r.Stderr, err)
	return 1
}

// REPL is `brew irb`: lines from in, results to out, with irb's prompts
// (brew(main):001> and, inside an expression, brew(main):002*).
func REPL(in io.Reader, out io.Writer, o FormulaOptions, r FormulaRun, history func(string)) int {
	if r.Stderr == nil {
		r.Stderr = os.Stderr
	}
	o.Path = "(brew)"
	s, err := NewScriptSession(o, r, nil)
	if err != nil {
		fmt.Fprintln(r.Stderr, err)
		return 1
	}
	defer s.Close()
	rd := bufio.NewReader(in)
	n, start := 1, 1
	var buf strings.Builder
	for {
		mark := ">"
		if buf.Len() > 0 {
			mark = "*"
		}
		fmt.Fprintf(out, "brew(main):%03d%s ", n, mark)
		line, err := rd.ReadString('\n')
		if err != nil && line == "" {
			fmt.Fprintln(out)
			return 0
		}
		n++
		buf.WriteString(line)
		code := buf.String()
		if strings.TrimSpace(code) == "" {
			buf.Reset()
			start = n
			continue
		}
		if Incomplete(code) {
			continue
		}
		buf.Reset()
		if history != nil {
			history(strings.TrimRight(code, "\n"))
		}
		trimmed := strings.TrimSpace(code)
		if trimmed == "exit" || trimmed == "quit" {
			return 0
		}
		res, err := s.Eval(code, "(brew)", start)
		start = n
		var ex *Exit
		switch {
		case errors.As(err, &ex):
			return ex.Status
		case err != nil:
			fmt.Fprintln(r.Stderr, err)
		default:
			fmt.Fprintf(out, "=> %s\n", res)
		}
	}
}
