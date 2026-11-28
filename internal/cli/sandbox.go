package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/rubnogueira/mise-brew/internal/brewfile"
	"github.com/rubnogueira/mise-brew/internal/homebrew"
	"github.com/rubnogueira/mise-brew/internal/paths"
	"github.com/rubnogueira/mise-brew/internal/sandbox"
	"github.com/rubnogueira/mise-brew/internal/ui"
)

// Formula code runs in Homebrew's sandbox: each phase (fetch, build,
// post-install, test) is a child mise-brew (`brew __formula-phase`) that
// the sandbox confines, as Homebrew runs build.rb, postinstall.rb and
// test.rb, with the rules FormulaInstaller and `brew test` give them.

// inSandboxEnv marks the child, which must not sandbox itself again.
const inSandboxEnv = "MISEBREW_IN_SANDBOX"

var warnedNoSandbox sync.Map

// useSandbox is Sandbox.use_for?: not inside our own sandbox, and only
// where the platform's sandbox works (with a warning, once, otherwise).
func useSandbox(step string, warn bool) bool {
	if os.Getenv(inSandboxEnv) != "" {
		return false
	}
	if ok, why := sandbox.Available(); !ok {
		if _, done := warnedNoSandbox.LoadOrStore(step, true); !done && warn {
			ui.Opoo("Sandbox unavailable: %s without sandboxing!", step)
			if ui.Verbose && why != "" {
				ui.Opoo("%s", why)
			}
		}
		return false
	}
	return true
}

// newSandbox is a profile with this installation's paths.
func newSandbox() *sandbox.Sandbox {
	var readable []string
	if self, err := os.Executable(); err == nil {
		readable = append(readable, self)
		if r, err := filepath.EvalSymlinks(self); err == nil {
			readable = append(readable, r)
		}
	}
	if d := os.Getenv("MISE_DATA_DIR"); d != "" {
		readable = append(readable, d)
	}
	s := sandbox.New(sandbox.Env{
		Prefix: paths.BrewPrefix(), Repository: paths.BrewRepository(), Cache: paths.MiseBrewCacheDir(),
		Logs: logsRoot(), Temp: buildTemp(), BrewFile: filepath.Join(paths.BrewPrefix(), "bin", "brew"),
		Readable: readable, Home: paths.HomeDir(),
	})
	s.Warn = func(format string, a ...any) { ui.Opoo(format, a...) }
	return s
}

// logsRoot is HOMEBREW_LOGS.
func logsRoot() string {
	if v := os.Getenv("HOMEBREW_LOGS"); v != "" {
		return v
	}
	if strings.HasSuffix(logsDir(), "Homebrew") && paths.IsDir(filepath.Dir(logsDir())) {
		return logsDir()
	}
	return filepath.Join(paths.HomeDir(), ".cache", "Homebrew", "Logs")
}

// packageManagerCaches are Homebrew::PackageManagerCache.paths.
func packageManagerCaches() []string {
	var out []string
	for _, n := range []string{"bundler_cache", "cabal_cache", "cargo_cache", "composer_cache", "gclient_cache", "gem_cache",
		"glide_home", "go_cache", "go_mod_cache", "hex_cache", "java_cache", "npm_cache", "nuget_cache", "pip_cache",
		"pnpm_cache", "uv_cache", "yarn_cache", "zig_cache"} {
		out = append(out, filepath.Join(paths.MiseBrewCacheDir(), n))
	}
	return out
}

// addBuildSandboxRules are FormulaInstaller#add_build_sandbox_rules.
func addBuildSandboxRules(s *sandbox.Sandbox, src, logs, logName string) {
	s.AllowReadIfExists(src, sandbox.Literal)
	_ = os.MkdirAll(logs, 0o755)
	s.Logfile = filepath.Join(logs, logName+".sandbox.log")
	s.AllowWriteLog(logs)
	s.AllowCVS()
	s.AllowFossil()
}

// formulaPolicy is what the formula declares about its phases: network
// access (with $HOMEBREW_FORMULA_*_NETWORK) and whether it has `fetch`.
func formulaPolicy(f *homebrew.Formula, data []byte, src string, bo buildOptions) brewfile.FormulaRunResult {
	run := formulaRun(f, "policy", bo, nil)
	res, err := brewfile.RunFormula(data, formulaOptions(f, src), run)
	if err != nil || res.Network == nil {
		res.Network = map[string]bool{"build": true, "test": true, "postinstall": true}
		for _, p := range []string{"build", "test", "postinstall"} {
			if v := os.Getenv("HOMEBREW_FORMULA_" + strings.ToUpper(p) + "_NETWORK"); v != "" {
				res.Network[p] = v == "allow"
			}
		}
	}
	return res
}

// phaseSpec is what the sandboxed child needs to run a phase.
type phaseSpec struct {
	Formula, Source, Phase, Version, Staging, Result string
	Head, Verbose, KeepTmp, Git                      bool
	Env                                              []string
	Build                                            buildOptionsJSON
}

type buildOptionsJSON struct {
	Head, KeepTmp, IgnoreDeps, IncludeTest, SkipPostInstall, Interactive, Git, AsDep, Force bool
	BuildBottle, DebugSymbols                                                               bool
	BottleArch, CC                                                                          string
}

func (b buildOptions) toJSON() buildOptionsJSON {
	return buildOptionsJSON{b.head, b.keepTmp, b.ignoreDeps, b.includeTest, b.skipPostInstall, b.interactive, b.git, b.asDep, b.force,
		b.buildBottle, b.debugSymbols, b.bottleArch, b.cc}
}

func (j buildOptionsJSON) options() buildOptions {
	return buildOptions{head: j.Head, keepTmp: j.KeepTmp, ignoreDeps: j.IgnoreDeps, includeTest: j.IncludeTest,
		skipPostInstall: j.SkipPostInstall, interactive: j.Interactive, git: j.Git, asDep: j.AsDep, force: j.Force,
		buildBottle: j.BuildBottle, debugSymbols: j.DebugSymbols, bottleArch: j.BottleArch, cc: j.CC}
}

type phaseResult struct {
	Result brewfile.FormulaRunResult
	Error  *brewfile.FormulaError
	Other  string
}

// runPhase runs one of a formula's phases: in a sandboxed child when s is
// not nil, in this process otherwise.
func runPhase(f *homebrew.Formula, data []byte, src string, run brewfile.FormulaRun, bo buildOptions, s *sandbox.Sandbox, passthrough bool) (brewfile.FormulaRunResult, error) {
	if s == nil {
		return brewfile.RunFormula(data, formulaOptions(f, src), run)
	}
	dir, err := os.MkdirTemp(buildTemp(), "misebrew-phase")
	if err != nil {
		return brewfile.FormulaRunResult{}, err
	}
	defer os.RemoveAll(dir)
	spec := phaseSpec{
		Formula: homebrew.QualifiedFormulaName(f), Source: src, Phase: run.Phase, Version: run.Version, Staging: run.Staging,
		Head: run.Head, Verbose: run.Verbose, KeepTmp: run.KeepTmp, Git: run.Git, Env: run.Env, Build: bo.toJSON(),
		Result: filepath.Join(dir, "result.json"),
	}
	js, _ := json.Marshal(spec)
	specPath := filepath.Join(dir, "spec.json")
	if err := os.WriteFile(specPath, js, 0o600); err != nil {
		return brewfile.FormulaRunResult{}, err
	}
	s.AllowWritePath(dir)
	s.AllowRead(dir, sandbox.Subpath)
	self, err := os.Executable()
	if err != nil {
		return brewfile.FormulaRunResult{}, err
	}
	env := append(os.Environ(), inSandboxEnv+"=1")
	runErr := s.Run([]string{self, "__formula-phase", specPath}, env, sandbox.RunOptions{
		Passthrough: passthrough, RetainTmp: bo.keepTmp || bo.debugSymbols, Verbose: ui.Verbose,
	})
	var pr phaseResult
	b, err := os.ReadFile(spec.Result)
	if err != nil || json.Unmarshal(b, &pr) != nil {
		if runErr != nil {
			return brewfile.FormulaRunResult{}, fmt.Errorf("%s: the sandboxed %s phase failed: %v", f.Name, run.Phase, runErr)
		}
		return brewfile.FormulaRunResult{}, fmt.Errorf("%s: the sandboxed %s phase gave no result", f.Name, run.Phase)
	}
	switch {
	case pr.Error != nil:
		return pr.Result, pr.Error
	case pr.Other != "":
		return pr.Result, errors.New(pr.Other)
	}
	return pr.Result, nil
}

// cmdFormulaPhase is the sandboxed child: `brew __formula-phase SPEC`.
func cmdFormulaPhase(args []string) {
	if len(args) != 1 {
		ui.Odie("Invalid usage: __formula-phase SPEC")
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		ui.Odie("%v", err)
	}
	var spec phaseSpec
	if err := json.Unmarshal(b, &spec); err != nil {
		ui.Odie("%v", err)
	}
	ui.Verbose = ui.Verbose || spec.Verbose
	write := func(pr phaseResult) {
		js, _ := json.Marshal(pr)
		if err := os.WriteFile(spec.Result, js, 0o600); err != nil {
			ui.Odie("%v", err)
		}
	}
	f := homebrew.LookupFormula(spec.Formula)
	if f == nil {
		write(phaseResult{Other: fmt.Sprintf("No available formula with the name %q.", spec.Formula)})
		return
	}
	data, err := os.ReadFile(spec.Source)
	if err != nil {
		write(phaseResult{Other: err.Error()})
		return
	}
	bo := spec.Build.options()
	run := formulaRun(f, spec.Phase, bo, spec.Env)
	run.Version, run.Staging, run.Head, run.KeepTmp, run.Git = spec.Version, spec.Staging, spec.Head, spec.KeepTmp, spec.Git
	run.Stdout, run.Stderr = os.Stdout, os.Stderr
	res, err := brewfile.RunFormula(data, formulaOptions(f, spec.Source), run)
	pr := phaseResult{Result: res}
	var fe *brewfile.FormulaError
	switch {
	case errors.As(err, &fe):
		pr.Error = fe
	case err != nil:
		pr.Other = err.Error()
	}
	write(pr)
}
