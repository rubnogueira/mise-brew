package brewfile

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Formula files are evaluated by the same interpreter as Brewfiles, with
// formula_prelude.rb (Homebrew's Formula DSL) loaded first.

//go:embed formula_prelude.rb
var formulaPrelude string

//go:embed cask_prelude.rb
var caskPrelude string

var (
	preludeOnce sync.Once
	preludeBody []node
	preludeErr  error

	caskPreludeOnce sync.Once
	caskPreludeBody []node
	caskPreludeErr  error
	// platformMu serialises evaluations that simulate another platform
	// (hostOS, hostArch and macosVersionFn are package state).
	platformMu sync.Mutex
)

// preludeFirstLine numbers the prelude's lines apart from the formula's.
const (
	preludeFirstLine     = 100001
	caskPreludeFirstLine = 200001
)

func where(path string, line int) string {
	if line >= livecheckFirstLine {
		return fmt.Sprintf("livecheck_runtime.rb:%d", line-livecheckFirstLine+1)
	}
	if line >= buildPreludeFirstLine {
		return fmt.Sprintf("formula_build.rb:%d", line-buildPreludeFirstLine+1)
	}
	if line >= caskPreludeFirstLine {
		return fmt.Sprintf("cask_prelude.rb:%d", line-caskPreludeFirstLine+1)
	}
	if line >= preludeFirstLine {
		return fmt.Sprintf("formula_prelude.rb:%d", line-preludeFirstLine+1)
	}
	return fmt.Sprintf("%s:%d", path, line)
}

// FormulaPlatform is the system a formula is described for.
type FormulaPlatform struct {
	OS           string // "macos" or "linux"
	Arch         string // "arm64" or "x86_64"
	MacOSVersion string // "15", "27", ... (macOS only)
	// Host, when set, is the machine doing the evaluating, which some
	// formula code consults rather than the platform described:
	// Hardware::CPU, shared_library, keg-only rules. Homebrew generates
	// its API on arm64 macOS this way; when mise-brew evaluates a formula
	// for this machine both are the same.
	Host *FormulaPlatform
}

// FormulaOptions say which formula a source file is and where it would live.
type FormulaOptions struct {
	Name, FullName, Tap string
	Path                string           // the .rb file, for __FILE__ and local patches
	Platform            *FormulaPlatform // nil: this machine
	// Paths default to Homebrew's API placeholders ($HOMEBREW_PREFIX, ...).
	Prefix, Cellar, Repository, Cache string
	BottleRoot                        string // default root_url of bottle blocks
	Today                             string // for deprecate!/disable! dates; default today
	// FormulaVersion is another formula's version, "" if unknown.
	FormulaVersion func(name string) string
	// Language is the cask language to evaluate (Cask::Config languages).
	Language string
}

// FormulaClassName is Formulary.class_s: the class a formula file defines.
func FormulaClassName(name string) string {
	if name == "" {
		return ""
	}
	s := strings.ToUpper(name[:1]) + strings.ToLower(name[1:])
	s = regexp.MustCompile(`[-_.\s]([a-zA-Z0-9])`).ReplaceAllStringFunc(s, func(m string) string {
		return strings.ToUpper(m[1:])
	})
	s = strings.ReplaceAll(s, "+", "x")
	return regexp.MustCompile(`(.)@(\d)`).ReplaceAllString(s, "${1}AT${2}")
}

func hostPlatform() FormulaPlatform {
	p := FormulaPlatform{OS: "linux", Arch: "x86_64"}
	if hostOS == "darwin" {
		p.OS = "macos"
		p.MacOSVersion = strings.SplitN(hostMacOSVersion(), ".", 2)[0]
		if v := hostMacOSVersion(); strings.HasPrefix(v, "10.") {
			p.MacOSVersion = strings.Join(strings.SplitN(v, ".", 3)[:2], ".")
		}
	}
	if hostArch == "arm64" {
		p.Arch = "arm64"
	}
	return p
}

// EvalFormula evaluates a formula file and returns its description in the
// JSON shape of Homebrew's formula API. incomplete reports parts of the file
// outside what the interpreter can evaluate.
func EvalFormula(src []byte, o FormulaOptions) (apiJSON string, incomplete bool, err error) {
	return evalPackage(src, o, false, func(in *rbInterp) (rbValue, error) {
		base, _ := in.consts["Formula"].(*rbUserClass)
		klass := in.formulaClass(base, o.Name)
		if klass == nil {
			return nil, errors.New(o.Name + ": no Formula subclass found")
		}
		return in.callClass(klass, "to_api_hash", nil, nil, 0), nil
	})
}

// EvalCask evaluates a cask file (`cask "token" do ... end`) and returns its
// description in the JSON shape of Homebrew's cask API. Name is the token.
func EvalCask(src []byte, o FormulaOptions) (apiJSON string, incomplete bool, err error) {
	return evalPackage(src, o, true, func(in *rbInterp) (rbValue, error) {
		c, ok := in.gvars["$misebrew_cask"].(*rbInstance)
		if !ok {
			return nil, errors.New(o.Name + ": no cask block found")
		}
		return in.callInstance(c, "to_api_hash", nil, nil, 0), nil
	})
}

// DescribeCask evaluates a cask file and returns what `brew audit` checks
// beyond its API hash (CaskDSL#misebrew_audit_hash), as JSON.
func DescribeCask(src []byte, o FormulaOptions) (string, error) {
	out, _, err := evalPackage(src, o, true, func(in *rbInterp) (rbValue, error) {
		c, ok := in.gvars["$misebrew_cask"].(*rbInstance)
		if !ok {
			return nil, errors.New(o.Name + ": no cask block found")
		}
		return in.callInstance(c, "misebrew_audit_hash", nil, nil, 0), nil
	})
	return out, err
}

// evalPackage runs the preludes and src, then finish, for EvalFormula and
// EvalCask.
func evalPackage(src []byte, o FormulaOptions, cask bool, finish func(in *rbInterp) (rbValue, error)) (apiJSON string, incomplete bool, err error) {
	preludeOnce.Do(func() { preludeBody, preludeErr = parseRuby(formulaPrelude, preludeFirstLine) })
	if preludeErr != nil {
		return "", false, fmt.Errorf("formula prelude: %w", preludeErr)
	}
	if cask {
		caskPreludeOnce.Do(func() { caskPreludeBody, caskPreludeErr = parseRuby(caskPrelude, caskPreludeFirstLine) })
		if caskPreludeErr != nil {
			return "", false, fmt.Errorf("cask prelude: %w", caskPreludeErr)
		}
	}
	plat := hostPlatform()
	if o.Platform != nil {
		plat = *o.Platform
		platformMu.Lock()
		oldOS, oldArch, oldFn := hostOS, hostArch, macosVersionFn
		host := plat
		if plat.Host != nil {
			host = *plat.Host
		}
		// OS.mac? describes the platform; Hardware::CPU is the host's
		hostOS, hostArch = map[string]string{"macos": "darwin"}[plat.OS], map[string]string{"x86_64": "amd64"}[host.Arch]
		if hostOS == "" {
			hostOS = plat.OS
		}
		if hostArch == "" {
			hostArch = host.Arch
		}
		mv := plat.MacOSVersion
		macosVersionFn = func() string { return mv }
		defer func() {
			hostOS, hostArch, macosVersionFn = oldOS, oldArch, oldFn
			platformMu.Unlock()
		}()
	}
	if o.FullName == "" {
		o.FullName = o.Name
	}
	def := func(s *string, v string) {
		if *s == "" {
			*s = v
		}
	}
	def(&o.Prefix, "$HOMEBREW_PREFIX")
	def(&o.Cellar, "$HOMEBREW_CELLAR")
	def(&o.Repository, "$HOMEBREW_REPOSITORY")
	def(&o.Cache, "$HOMEBREW_CACHE")
	def(&o.BottleRoot, "https://ghcr.io/v2/homebrew/core")
	def(&o.Today, todayUTC())
	defaultPrefix := "/home/linuxbrew/.linuxbrew"
	if plat.OS == "macos" {
		defaultPrefix = map[bool]string{true: "/opt/homebrew", false: "/usr/local"}[plat.Arch == "arm64"]
	}
	in := newInterp(o.Path, o.Path)
	in.stdout, in.stderr = discard{}, discard{}
	in.formulaVersion = o.FormulaVersion
	if in.formulaVersion == nil {
		in.formulaVersion = func(string) string { return "" }
	}
	if os.Getenv("MISEBREW_FORMULA_DEBUG") != "" {
		in.stderr = os.Stderr
	}
	if o.Prefix == "$HOMEBREW_PREFIX" {
		// as Homebrew does while it generates the API
		home := "/$HOME"
		in.env["HOME"] = &home
	}
	for k, v := range map[string]string{
		"MISEBREW_FORMULA_NAME": o.Name, "MISEBREW_FORMULA_FULL_NAME": o.FullName, "MISEBREW_FORMULA_TAP": o.Tap,
		"MISEBREW_PREFIX": o.Prefix, "MISEBREW_CELLAR": o.Cellar, "MISEBREW_REPOSITORY": o.Repository,
		"MISEBREW_CACHE": o.Cache, "MISEBREW_BOTTLE_ROOT": o.BottleRoot, "MISEBREW_TODAY": o.Today,
		"MISEBREW_OS": plat.OS, "MISEBREW_ARCH": plat.Arch, "MISEBREW_MACOS_VERSION": plat.MacOSVersion,
		"MISEBREW_DEFAULT_PREFIX": defaultPrefix,
		"MISEBREW_HOST_OS":        hostOf(plat).OS, "MISEBREW_HOST_ARCH": hostOf(plat).Arch,
		"MISEBREW_HOST_MACOS_VERSION": hostOf(plat).MacOSVersion,
		"MISEBREW_CASK_FULL_TOKEN":    o.FullName, "MISEBREW_CASK_TAP": o.Tap,
		"MISEBREW_CASK_LANGUAGE": o.Language,
	} {
		in.consts[k] = v
	}
	in.consts["MISEBREW_API_MODE"] = o.Prefix == "$HOMEBREW_PREFIX"
	defer func() {
		if r := recover(); r != nil {
			switch e := r.(type) {
			case *rbError:
				err = fmt.Errorf("%s: %s (%s)", o.Name, e.message(), where(o.Path, e.line))
			case *rbParseGap:
				err = &UnsupportedSyntaxError{File: e.file, Line: e.err.line, Msg: e.err.msg}
			case *rbUnknown:
				err = fmt.Errorf("%s: can't evaluate %s", o.Name, e.what)
				incomplete = true
			default:
				err = fmt.Errorf("%s: internal error: %v", o.Name, r)
			}
		}
	}()
	sc := newScope(nil, &frame{name: "<main>"})
	in.evalBody(preludeBody, sc)
	if cask {
		in.evalBody(caskPreludeBody, sc)
	}
	in.evalSource(string(src), o.Path, sc)
	h, ferr := finish(in)
	if ferr != nil {
		return "", in.incomplete, ferr
	}
	return in.jsonGenerate(h, false, 0), in.incomplete, nil
}

func todayUTC() string { return time.Now().UTC().Format("2006-01-02") }

func hostOf(p FormulaPlatform) FormulaPlatform {
	if p.Host != nil {
		return *p.Host
	}
	return p
}

// formulaClass finds the Formula subclass named like the formula, or the
// last one the file defined.
func (in *rbInterp) formulaClass(base *rbUserClass, name string) *rbUserClass {
	want := FormulaClassName(name)
	var last *rbUserClass
	for _, k := range sortedKeys(in.consts) {
		c, ok := in.consts[k].(*rbUserClass)
		if !ok || c == base || base == nil || !c.isA(base) || !unicode.IsUpper(rune(k[0])) {
			continue
		}
		if k == want {
			return c
		}
		if !strings.HasSuffix(k, "Formula") && k != "ScriptFileFormula" {
			last = c
		}
	}
	return last
}

// DescribeFormula is what developer commands read from a formula file:
// specs with their resources and patches, pypi_packages and the basics, as
// JSON (Formula.misebrew_describe).
func DescribeFormula(src []byte, o FormulaOptions) (string, error) {
	out, _, err := evalPackage(src, o, false, func(in *rbInterp) (rbValue, error) {
		base, _ := in.consts["Formula"].(*rbUserClass)
		klass := in.formulaClass(base, o.Name)
		if klass == nil {
			return nil, errors.New(o.Name + ": no Formula subclass found")
		}
		return in.callClass(klass, "misebrew_describe", nil, nil, 0), nil
	})
	return out, err
}
