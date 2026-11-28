package brewfile

import (
	_ "embed"
	"fmt"
	"sync"
)

//go:embed livecheck_runtime.rb
var livecheckRuntime string

const livecheckFirstLine = 400001

var (
	livecheckOnce sync.Once
	livecheckBody []node
	livecheckErr  error
)

// LivecheckOptions are run_checks' switches, and what the cli knows about
// the package: an installed HEAD keg's version and when the formula last
// changed (for `throttle days:`).
type LivecheckOptions struct {
	FullName, CheckResources, JSON, NewerOnly, ExtractPlist, Debug, Quiet, Verbose bool
	HeadVersion                                                                    string
	LastUpdated                                                                    int64
}

// RunLivecheck is one package of `brew livecheck`: src is the formula (or,
// with cask, the cask) file. It returns the package's result as JSON (an
// info hash, a status hash, or {"misebrew_print_skip": …} / {"misebrew_error": …}
// for text output; "null" when nothing is printed) and whether the check
// failed.
func RunLivecheck(src []byte, cask bool, o FormulaOptions, r FormulaRun, lo LivecheckOptions) (out string, failed bool, err error) {
	livecheckOnce.Do(func() { livecheckBody, livecheckErr = parseRuby(livecheckRuntime, livecheckFirstLine) })
	if livecheckErr != nil {
		return "", false, fmt.Errorf("livecheck runtime: %w", livecheckErr)
	}
	if cask {
		caskPreludeOnce.Do(func() { caskPreludeBody, caskPreludeErr = parseRuby(caskPrelude, caskPreludeFirstLine) })
		if caskPreludeErr != nil {
			return "", false, fmt.Errorf("cask prelude: %w", caskPreludeErr)
		}
	}
	if r.Phase == "" {
		r.Phase = "livecheck"
	}
	in, err := newFormulaInterp(src, &o, &r)
	if err != nil {
		return "", false, err
	}
	defer func() {
		if rec := recover(); rec != nil {
			switch e := rec.(type) {
			case *rbError:
				err = &FormulaError{Class: e.class, Msg: e.msg, Where: where(o.Path, e.line)}
			case *rbParseGap:
				err = &UnsupportedSyntaxError{File: e.file, Line: e.err.line, Msg: e.err.msg}
			case *rbUnknown:
				err = fmt.Errorf("%s: can't evaluate %s", o.Name, e.what)
			default:
				err = fmt.Errorf("%s: internal error: %v", o.Name, rec)
			}
		}
	}()
	defer in.stopThreads()
	defer in.reapProcs()
	in.consts["MISEBREW_LIVECHECK_HEAD_VERSION"] = lo.HeadVersion
	in.consts["MISEBREW_LIVECHECK_LAST_UPDATED"] = lo.LastUpdated
	sc := newScope(nil, &frame{name: "<main>"})
	in.evalBody(preludeBody, sc)
	in.evalBody(buildPreludeBody, sc)
	if cask {
		in.evalBody(caskPreludeBody, sc)
	}
	in.evalBody(livecheckBody, sc)
	in.evalSource(string(src), o.Path, sc)
	var pkg rbValue
	if cask {
		c, ok := in.gvars["$misebrew_cask"].(*rbInstance)
		if !ok {
			return "", false, fmt.Errorf("%s: no cask block found", o.Name)
		}
		pkg = c
	} else {
		base, _ := in.consts["Formula"].(*rbUserClass)
		klass := in.formulaClass(base, o.Name)
		if klass == nil {
			return "", false, fmt.Errorf("%s: no Formula subclass found", o.Name)
		}
		f := in.callClass(klass, "new", nil, nil, 0)
		if inst, ok := f.(*rbInstance); ok {
			inst.ivars["@misebrew_full_name"] = o.FullName
		}
		pkg = f
		in.gvars["$misebrew_livecheck_owner"] = f
	}
	opts := newHash()
	for k, v := range map[string]bool{"full_name": lo.FullName, "check_resources": lo.CheckResources, "json": lo.JSON,
		"newer_only": lo.NewerOnly, "extract_plist": lo.ExtractPlist, "debug": lo.Debug, "quiet": lo.Quiet, "verbose": lo.Verbose} {
		opts.set(rbSym(k), v)
	}
	in.gvars["$misebrew_lc_pkg"] = pkg
	in.gvars["$misebrew_lc_opts"] = opts
	in.strictGaps = true
	in.evalSource("$misebrew_lc_result = Homebrew::Livecheck.check($misebrew_lc_pkg, **$misebrew_lc_opts)\n"+
		"$misebrew_lc_failed = Misebrew::LC.failed?\n", "livecheck", sc)
	return in.jsonGenerate(in.gvars["$misebrew_lc_result"], false, 0), truthy(in.gvars["$misebrew_lc_failed"]), nil
}
