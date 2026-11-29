# Contributing

Bug reports and pull requests are welcome.

## Setup

```sh
mise install      # Go version from mise.toml
mise run test     # go vet + go test ./...
mise run build    # bin/brew
test/homebrew/run.sh   # Homebrew's own specs and code against mise-brew (needs Ruby 3.4)
```

## Layout

| Path | What lives there |
| --- | --- |
| `cmd/brew` | `main` package: calls `cli.Main` |
| `internal/cli` | command table, flag specs, every `brew` command |
| `internal/homebrew` | API cache, taps, platform/bottle tags, Cellar/Caskroom, linking, prefix lock |
| `internal/mise` | running mise, editing mise config declarations and entry options (pins, `adopt`) |
| `internal/cask` | native cask `uninstall`/`zap` stanzas |
| `internal/brewfile` | the Ruby lexer, parser and interpreter (`rb_*.go`) and what runs on it: Brewfiles (`rb_dsl.go` is Homebrew's `Bundle::Dsl`; plus the line-based fallback reader and `Path`, `Bundle::Brewfile.path`), formula and cask files (`formula_prelude.rb` and `cask_prelude.rb`, Homebrew's Formula and Cask DSL, read by `EvalFormula`/`EvalCask` into the API's JSON) and a formula's `install`/`post_install_steps`/`test` code (`formula_build.rb` with `RunFormula`; files, processes and downloads through the `__mb_*` builtins in `rb_build.go`; processes and pipes in `rb_proc.go`, sockets and digests in `rb_net.go`, threads in `rb_thread.go`, YAML/REXML/X.509/URI/Mach-O in `rb_stdlib.go`, system facts in `rb_sys.go`); `testdata/eval` holds golden Brewfiles that `test/homebrew` also evaluates with Homebrew |
| `internal/cli/build.go` | source builds, `brew test`, `brew postinstall`: dependencies via mise, downloads and checkouts, unpacking, receipts, linking; each phase runs as `brew __formula-phase` in the sandbox (`sandbox.go`); `superenv_hb.go` is Homebrew's superenv setup with its shims (`hbshims/`, BSD-2), `keg_finish.go` the post-build keg steps (service files, debug symbols, bottle builds), `sbom.go` the SPDX SBOM |
| `internal/cli/bottle.go`, `bottle_merge.go`, `elfedit.go` | `brew bottle`: keg relocation to placeholders (text, ELF run paths and interpreters, Mach-O install names), the relocatability scan, tarball, JSON and `--merge --write` |
| `internal/cli/history.go`, `pinned.go`, `devcmds.go` | a formula's history through the GitHub API (or a local clone's git): pinned versions on a new machine, `brew extract`, `brew tap-new` (templates in `hbtemplates/`, BSD-2) |
| `internal/cli/trust.go`, `internal/homebrew/trust.go` | tap trust (`brew trust`, enforcement when a tap formula or cask is evaluated) |
| `internal/cli/ruby.go`, `internal/brewfile/rb_script.go` | `brew ruby` and `brew irb` on the interpreter |
| `internal/cli/usercmds.go`, `source.go` | `exec`, `sandbox-exec`, `version-install`, `*env-sync`, `as-*-user`, `source` |
| `internal/brewfile/livecheck_runtime.rb`, `livecheck_run.go`, `rb_livecheck.go`; `internal/cli/livecheck.go` | `brew livecheck`: Homebrew's livecheck DSL and strategies as a Ruby runtime for the interpreter, its network side (curl, git ls-remote, GitHub API) in Go, and package selection and output in the cli |
| `internal/cli/mcp.go`, `verify.go`, `gist_logs.go`, `unbottled.go`, `create.go`, `bump_revision.go` | the developer commands of the same names |
| `internal/cli/audit.go`, `audit_cask.go`, `hbdata/spdx.json` | `brew audit`: `FormulaAuditor`, `ResourceAuditor`, `TapAuditor`, `Cask::Audit` (checks run in Homebrew's definition order), with the SPDX license index |
| `internal/cli/rbedit.go`, `rbedit_cask.go` | a source-preserving editor for formula and cask files: `Utils::AST` (`FormulaAST`, `CaskAST`) on a string-, comment- and heredoc-aware scan. Check changes to it against Homebrew's own `Utils::AST` on every homebrew-core formula and homebrew-cask cask (Ruby with the `rubocop-ast` gem, outside the repository) |
| `internal/cli/bump.go`, `bump_formula_pr.go`, `bump_cask_pr.go`, `bump_unversioned.go`, `bump_python_resources_pr.go`, `bump_shared.go`, `github_api.go` | the bump commands and the PR flow (`Homebrew::Bump`, the GitHub API) |
| `internal/cli/vulns.go`, `lgtm.go`, `benchmark.go`, `generate_zap.go`, `caskdev.go`, `pypi.go`, `cpan.go`, `local_bottle.go`; `internal/phase` | `vulns` (OSV.dev), `lgtm`, `benchmark` with `HOMEBREW_PHASE_TIMINGS`, `generate-zap`, the cask token/appcast/compatibility helpers, PyPI and CPAN resources, local bottle installs |

| `internal/sandbox` | Homebrew's sandbox rules, enforced with Seatbelt (`sandbox-exec`) on macOS and Landlock + seccomp on Linux (`brew __misebrew-sandbox` re-execs itself to apply them), commands in their own PTY |
| `internal/superenv` | the Go port of Homebrew's `super/cc` compiler shim (`brew __superenv-cc`) |
| `internal/version` | Homebrew's `Version`/`PkgVersion` comparison, token by token |
| `test/homebrew` | the conformance check against Homebrew: shims for Homebrew's specs, the Ruby oracle, a Brewfile corpus |
| `internal/paths`, `internal/ui`, `internal/buildinfo` | locations, output helpers, version stamp |

## Rules of thumb

- Match Homebrew's output, flags and exit codes; document anything that can't match
  in the README's "What cannot match Homebrew" section.
- When the interpreter, a prelude or version comparison changes, run
  `test/homebrew/run.sh`; a Brewfile that shows a difference belongs in
  `test/homebrew/brewfiles` (or `internal/brewfile/testdata/eval`). For a quick check
  of some formulae against the API: `MISEBREW_CORE_TAP=<homebrew-core checkout>
  MISEBREW_FORMULA_JSON=<formula.json> MISEBREW_FORMULA_ONLY=jq,hello go test
  ./internal/brewfile -run TestFormulaAPI` (`MISEBREW_CASK_*` and `TestCaskAPI` for
  casks); `MISEBREW_FORMULA_DEBUG=1` shows what the interpreter skipped.
- Changes to `formula_build.rb` are covered by `TestRunFormula*`; a real build in a
  scratch prefix needs `MISEBREW_PREFIX`, `MISE_SYSTEM_BREW_PREFIX` (set from it for
  mise children) and isolated `MISE_{DATA,CONFIG,CACHE,STATE}_DIR`, which
  `test/source-builds.sh` sets up. Something formula code needs from Ruby goes into
  `formula_build.rb`, on top of a `__mb_*` builtin when it needs Go; methods on builtin
  types go in a `Misebrew<Type>Ext` module and class methods of builtin modules (`ENV`,
  `File`, `Hardware::CPU`) in `Misebrew<Name>Ops`.
- Every name a user types must pass `homebrew.ValidName` before it is joined onto a
  path, and anything that deletes must check it stays inside the Cellar, Caskroom or
  the cask's declared paths.
- Tests must never touch the real prefix, mise config or `$HOME`: use
  `testutil.FakePrefix` and `t.Setenv("HOME", t.TempDir())`.
- Commits follow [Conventional Commits](https://www.conventionalcommits.org/).
