# mise-brew

[![CI](https://github.com/rubnogueira/mise-brew/actions/workflows/ci.yml/badge.svg)](https://github.com/rubnogueira/mise-brew/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/rubnogueira/mise-brew)](https://github.com/rubnogueira/mise-brew/releases/latest)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A drop-in `brew` command for machines whose Homebrew packages are managed by
[`mise bootstrap packages`](https://mise.jdx.dev/bootstrap/packages/) instead of Homebrew.

`brew install jq` becomes `mise bootstrap packages use -g brew:jq`: mise pours the
bottle **and records `brew:jq` in your mise config**, so your machine stays
reproducible from one file. Everything else (queries, linking, services, Brewfiles,
cleanup, cask removal) is implemented natively against the Homebrew prefix, mise's
cached copy of the formulae.brew.sh API and GitHub for third-party taps. Output, flags,
exit codes and `--help` follow Homebrew's, so scripts, editors and muscle memory keep
working.

> [!NOTE]
> mise-brew is not affiliated with Homebrew. `mise bootstrap packages` is still
> experimental in mise; mise-brew is tested against mise 2026.11.

## Install

mise-brew installs itself as `brew` in the Homebrew prefix (`/opt/homebrew` on Apple
Silicon, `/usr/local` on Intel Macs, `/home/linuxbrew/.linuxbrew` on Linux), which is
where scripts and `eval "$(brew shellenv)"` expect it. If Homebrew itself is installed
there, this replaces its `brew` command.

**From a release** (macOS and Linux, arm64 and amd64):

```sh
os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
curl -fsSLO "https://github.com/rubnogueira/mise-brew/releases/latest/download/mise-brew-$os-$arch.tar.gz"
curl -fsSL "https://github.com/rubnogueira/mise-brew/releases/latest/download/checksums.txt" |
  grep " mise-brew-$os-$arch.tar.gz\$" | shasum -a 256 -c -
tar -xzf "mise-brew-$os-$arch.tar.gz"
prefix=$("./mise-brew-$os-$arch/brew" --prefix)
mkdir -p "$prefix/bin" && install -m 0755 "mise-brew-$os-$arch/brew" "$prefix/bin/brew"
```

**With Go** (1.23 or newer):

```sh
go install github.com/rubnogueira/mise-brew/cmd/brew@latest
install -m 0755 "$(go env GOPATH)/bin/brew" "$("$(go env GOPATH)/bin/brew" --prefix)/bin/brew"
```

**From source**:

```sh
git clone https://github.com/rubnogueira/mise-brew && cd mise-brew
mise run install   # builds bin/brew and installs it as <prefix>/bin/brew
```

Then make sure the prefix is on your `PATH` (`eval "$(brew shellenv)"` in your shell
rc file) and run `brew doctor`.

To uninstall, delete `<prefix>/bin/brew`. Packages stay installed and declared in your
mise config.

## How commands map

| brew | mise-brew does |
| --- | --- |
| `install F` / `install --cask C` | `mise bootstrap packages use -g -y brew:F` / `brew-cask:C`; already declared anywhere → `apply` (no duplicate entry). Output is rewritten into Homebrew's (`==> Downloading`, `==> Pouring`, `🍺`), caveats are shown, and old versions are cleaned up afterwards. `--ask`, `--skip-link`, `--overwrite`, `--as-dependency`, `--only-dependencies`, `--require-sha`, `--quarantine`, `--display-times`, `--appdir`/`HOMEBREW_CASK_OPTS` work; `--adopt` declares the cask as `{ adopt = true }`, so mise takes over an identical app bundle that is already there. |
| `install --no-record F` | `mise bootstrap packages apply brew:F` (install without writing config) |
| `uninstall F` | removes `brew:F` from **every** mise config file that declares it, refuses if installed formulae or casks depend on it, deletes the keg (`--force`: all versions), then autoremoves orphaned dependencies (`HOMEBREW_NO_AUTOREMOVE=1` to skip) |
| `uninstall --cask C [--zap]` | removes `brew-cask:C` from config, runs the cask's `uninstall` stanza (launchctl, quit, signal, login items, kext, scripts, pkgutil, delete, trash, rmdir), removes the artifacts mise recorded in `.mise-cask.toml`, then `zap` with `--zap`. `-n` shows the plan. |
| `reinstall F` / `reinstall --cask C` | formula: the current keg is moved aside, `apply`, restored on failure or Ctrl-C; cask: Caskroom backed up, native uninstall (app bundles and other artifacts are moved aside, not deleted) + `apply`, Caskroom and artifacts restored on failure |
| `upgrade [F…]` | every outdated formula/cask (as `brew outdated` reports, minus pins) plus outdated dependents, passed explicitly to `mise bootstrap packages upgrade`; `--greedy*`, `HOMEBREW_UPGRADE_GREEDY(_CASKS)`, `-n`, `--ask` |
| `update` | refreshes mise's API cache and third-party tap metadata, lists outdated packages |
| `autoremove` | Homebrew's rule: removes formulae installed as dependencies that nothing needs (`--mise` = `mise bootstrap packages prune`); does nothing if mise's package status can't be read |
| `install -s F` / `--HEAD F` / `-i F` | builds from source without Ruby: the formula's own `install` method runs on mise-brew's interpreter (staging, patches, resources, superenv compiler shims with dependency rpaths, `std_*_args`, `inreplace`, virtualenvs, the Cleaner, then `post_install_steps`); dependencies are poured by mise, the keg is linked, gets a receipt and is declared in mise config (`--no-install`), which treats it as installed. A formula (or dependency) with no bottle for this machine is built this way too, without `-s`, as Homebrew does (mise itself would need Ruby for it); unmet `depends_on :macos`/`:linux`/`arch:`/`xcode:` requirements stop it with Homebrew's messages. Formula code gets threads, `YAML`, `REXML`, `OpenSSL::X509::Certificate`, `Date`, `URI`, `Set`, `Find`, sockets (TCP and UNIX), `IO.pipe`, `MachO.open`, and other formulae through `Formula[]`, `Keg`, `Tab`, `CoreTap` and dependency walks. `--keep-tmp`, `--cc`, `--ignore-dependencies`, `--include-test`, `--skip-post-install`, `--interactive [--git]`; also `reinstall -s`, `upgrade -s`, `fetch -s`/`--HEAD`, `--cache -s` |
| `test F` | runs the formula's `test do` block (Homebrew's assertions, `shell_output`, `pipe_output`, `testpath`) in a stdenv against the installed keg, bottle or source build |
| `postinstall F` | runs the formula's `post_install_steps` (Homebrew's InstallSteps runner, ported) against the keg; without the formula's source, reinstalls through mise |
| `tap U/R [URL]` / `untap` | `mise bootstrap packages brew tap` / `untap` |
| `bundle …` | Brewfiles are evaluated by a built-in Ruby interpreter, so no Ruby is needed: conditionals, `case`/`when` and `case`/`in` pattern matching, loops and iterators, methods (`def`, `...` forwarding, `method(:brew)`), classes and modules (`attr_*`, `include`, `extend self`, `super`, exception classes, `Comparable`/`Enumerable`), `Struct`/`Data`, `begin`/`rescue`, string interpolation and heredocs, `ENV`, `OS.mac?`/`OS.linux?`, `Hardware::CPU`, `MacOS.version`, `File`/`Dir`, `JSON`, `system` and backticks, `instance_eval(File.read(…))`, `require_relative`. Entries are checked and normalised as Homebrew's `Bundle::Dsl` does (same errors, e.g. `Invalid Brewfile: undefined method 'foo'`; a cask gets the `cask_args` declared before it). Anything outside the interpreter is warned about and marks the Brewfile as incomplete (see Safety). `brew`/`cask`/`mas`/`flatpak` (flathub) → `packages use`; `go`/`cargo`/`npm`/`uv` → `mise use` (cargo `source:` git URLs with `?branch=`/`tag=`/`rev=`, uv `source:` and `with:`); `flatpak` from other remotes (`remote:`, `url:`, `.flatpakref`), `krew`, `winget` (from WSL) and `vscode` → their own CLI. `whalebrew`, `cursor` and `antigravity` entries, which current Homebrew rejects, still work. Honours `link:` (incl. `:overwrite`), `conflicts_with:`, `restart_service:`, `start_service:`, `postinstall:`, `cask_args`/`args: { appdir: }`, `greedy:`; upgrades outdated entries unless `--no-upgrade`. `--global` and `HOMEBREW_BUNDLE_FILE(_GLOBAL)` resolve as in Homebrew. `check`, `list`, `dump` (with mas names, VS Code extensions, mise tools), `cleanup`, `exec`/`sh`/`env` (`--services`, `--check`), `add`, `remove`, `edit`. |
| `services …` | `launchctl` (macOS) / `systemctl --user` (Linux) with the plist/unit (and timer) shipped in the keg; `--all`, `--file`, `--sudo-service-user`, `--max-wait`, `--no-wait`, `--keep`, `--json` |
| `pin` / `unpin` | records the pin in `var/homebrew/pinned` like Homebrew **and** writes the pinned version into every mise config entry for the formula (`"brew:jq" = "1.7.1_1"`), which `mise bootstrap packages apply`/`upgrade` skip; `unpin` puts `"latest"` back. On a machine without that keg, `brew install`/`brew bundle` find the formula at that version in the tap's history (GitHub API, as `brew extract` searches git) and build it from source, pinned |
| `trust` / `untrust` | Homebrew's tap trust: formulae and casks from non-official taps load only once trusted (or named fully qualified on `install`/`reinstall`/`upgrade`), kept in `~/.homebrew/trust.json`; Brewfile `trusted:` options are applied by `bundle install`; `HOMEBREW_NO_REQUIRE_TAP_TRUST` turns it off |
| `exec` / `sandbox-exec` | runs a command with formulae (installed when missing) on `PATH`, optionally in the sandbox (`--sandbox=PATH`, `--deny-network`) |
| `extract` / `tap-new` / `version-install` | copy a formula version from the tap's history into a local tap under `Library/Taps` (`tap-new` writes Homebrew's templates and git repository), then install from it |
| `bottle` | bottles a keg installed with `--build-bottle`: placeholders in text and linkage, the relocatability check, a reproducible tarball, `--json`, `--merge [--write [--no-commit]]` into a local tap |
| `ruby` / `irb` | Ruby on mise-brew's interpreter with the formula runtime loaded (`brew ruby -e 'puts :jq.f.version'`) |
| `livecheck` | upstream version checks with Homebrew's strategies (Git, GitHub releases, PageMatch, HeaderMatch, JSON/XML/YAML, Sparkle, PyPI, npm, crates, …), `--json`, `--resources`, `--newer-only`, `--tap`, `--installed`, the watchlist, throttles and references |
| `create` / `bump-revision` | Homebrew's formula and cask templates; a revision bump committed in a local tap |
| `audit` | Homebrew's formula, cask and tap audits (`FormulaAuditor`, `ResourceAuditor`, `Cask::Audit`, `TapAuditor`): `--strict`, `--online`, `--new`, `--git` (history checks against `origin/HEAD`), `--os`/`--arch`, `--tap`, `--installed`, `--changed`, `--only`/`--except`, tap `audit_exceptions`, SPDX licenses, notability, repository archival, pre-releases, EOL dates, HTTPS availability; with `--online` casks are downloaded and their artifacts checked (signing, Rosetta, minimum macOS, artifact case) |
| `lgtm` | the `audit` and `test` steps of Homebrew's `lgtm` for the files changed from `main` |
| `bump`, `bump-formula-pr`, `bump-cask-pr`, `bump-unversioned-casks`, `bump-python-resources-pr` | outdated-version reports (livecheck, Repology, the release cooldown, open and duplicate PRs) and the formula/cask edits Homebrew makes (url, sha256, version, mirrors, revision, resources, arch- and OS-specific cask versions, patches included upstream), written with a source-preserving editor that is checked against Homebrew's `Utils::AST` on every homebrew-core formula and homebrew-cask cask; then a branch, commit, fork, push and pull request, or `--dry-run`, `--write-only [--commit]` and `--write-pr-to` |
| `vulns` | known vulnerabilities from OSV.dev for installed or named formulae (SBOM sources, patches that resolve them, fixes included in a release), `--json`, `--severity`, `--fix-type` |
| `update-python-resources`, `update-perl-resources`, `formula-python-resources` | resource blocks from pip (in the sandbox) and MetaCPAN |
| `generate-cask-token`, `find-appcast`, `generate-zap`, `bump-compatibility-version`, `benchmark` | as Homebrew; `benchmark` reads `HOMEBREW_PHASE_TIMINGS`, which mise-brew writes with its own phases (mise's download, checksum, pour and link steps among them) |
| `verify` / `gist-logs` / `unbottled` / `mcp-server` | bottle attestations through `gh attestation verify`; failed-build logs to a Gist; unbottled dependents from the API; Homebrew's MCP server |
| `source`, `--taps`, `nodenv-sync`/`pyenv-sync`/`rbenv-sync`, `as-brew-user`/`as-console-user` | as Homebrew |
| `link`, `unlink`, `tab`, `cleanup` | native on the prefix, holding mise's own lock (`var/homebrew/locks/mise-bootstrap.lock`) so they never race a mise run |
| `list`, `info`, `search`, `desc`, `deps`, `uses`, `leaves`, `missing`, `outdated`, `options`, `formulae`, `casks`, `which-formula`, `home`, `cat`, `log`, `formula`, `edit`, `linkage`, `fetch`, `unpack` | native: Cellar/Caskroom + API cache (with per-platform `variations` for formulae and casks, macOS bounds, requirements); third-party taps from GitHub; analytics, `log`, PR search and sources from the web |
| `--prefix`, `--cellar`, `--caskroom`, `--cache`, `--repository`, `--version`, `--env`, `shellenv`, `config`, `doctor`, `commands`, `command`, `help`, `sh`, `alias`, `unalias`, `command-not-found-init` | native; `shellenv` matches upstream's output for bash, zsh, fish, csh and pwsh; `--env`/`sh` provide a superenv with compiler shims that add dependency include/lib paths |

Homebrew aliases work (`ls`, `rm`, `remove`, `abv`, `dr`, `-S`, `ln`, `up`, `homepage`,
`--repo`, `--config`, …), as do external commands (`brew foo` runs `brew-foo` from
`PATH`) and `brew alias` aliases (`~/.brew-aliases`). Unknown options are rejected like
Homebrew does (`MISEBREW_LENIENT=1` to ignore them).

## Safety

mise-brew deletes files and edits your config, so it is deliberately conservative:

- Every formula, cask, tap, alias and version name is validated before it touches a
  path; `brew uninstall ..` is an error, not a way to delete the prefix. Deletions are
  re-checked to stay inside the Cellar, Caskroom or cache.
- Cask `uninstall`/`zap` stanzas never delete Homebrew's protected system and home
  directories (or anything reached through `..`), skip `~` paths when `$HOME` can't be
  resolved, and only use `sudo` outside your home directory.
- mise config edits go through a temporary file and an atomic rename, are re-parsed as
  TOML before they are written, are applied once per file even when it is reached
  through a symlink, and are rolled back if a later step fails.
- `brew bundle cleanup --force` (and `install --cleanup`) refuses to run when part of
  the Brewfile was outside the interpreter's Ruby subset, and skips packages declared in project (non-global) mise configs.
- mise runs its children with `MISEBREW_ACTIVE=1`; a `brew` called from inside a
  mise run (a cask script, a post-install step) answers read-only queries only.

See [SECURITY.md](SECURITY.md) to report a problem.

## Configuration

| Variable | Effect |
| --- | --- |
| `MISEBREW_CONFIG` | where new entries are written: `global` (default, `-g`), `local` (nearest `mise.toml`), or a config file path (`-p`) |
| `MISEBREW_ENV` | write to `mise.ENV.toml` (`-e ENV`) and run mise with `MISE_ENV=ENV` so those entries are seen everywhere |
| `MISEBREW_RECORD=0` | install without recording, like `--no-record` |
| `MISEBREW_PREFIX` | Homebrew prefix (default `/opt/homebrew`, `/usr/local`, or `/home/linuxbrew/.linuxbrew`) |
| `MISEBREW_MISE` | path to the `mise` binary |
| `MISEBREW_RAW_OUTPUT=1` | show mise's own output instead of Homebrew-style output (also with `--verbose`) |
| `MISEBREW_BOTTLE_TAG`, `MISEBREW_MACOS_VERSION` | override platform detection |
| `MISEBREW_HOMEBREW_VERSION` | version printed by `brew --version` |
| `MISEBREW_LENIENT=1` | accept unknown options |
| `MISE_CACHE_DIR`, `XDG_CACHE_HOME` | where mise's cache (API, bottles) is read from, as mise resolves it |
| Homebrew's own: `HOMEBREW_NO_INSTALL_CLEANUP`, `HOMEBREW_CLEANUP_PERIODIC_FULL_DAYS`, `HOMEBREW_CLEANUP_MAX_AGE_DAYS`, `HOMEBREW_NO_AUTOREMOVE`, `HOMEBREW_NO_INSTALLED_DEPENDENTS_CHECK`, `HOMEBREW_UPGRADE_GREEDY(_CASKS)`, `HOMEBREW_CASK_OPTS`, `HOMEBREW_NO_ANALYTICS`, `HOMEBREW_NO_ENV_HINTS`, `HOMEBREW_BUNDLE_FILE(_GLOBAL)`, `HOMEBREW_BUNDLE_NO_UPGRADE`, `HOMEBREW_GITHUB_API_TOKEN`, `HOMEBREW_EDITOR`, `HOMEBREW_BROWSER`, `HOMEBREW_CC`, `HOMEBREW_MAKE_JOBS`, `HOMEBREW_ENV=std`, `HOMEBREW_(NO_)COLOR`, `HOMEBREW_VERBOSE`, `HOMEBREW_DEBUG` | as in Homebrew |

Third-party taps are read through the GitHub API. Unauthenticated requests are limited
to 60 an hour; set `HOMEBREW_GITHUB_API_TOKEN` if you use many taps.

## What cannot match Homebrew

mise-brew does not need Ruby: Brewfiles, formulae and casks are evaluated by its own Ruby
interpreter (see Development for how that is checked against Homebrew). What remains:

- **Source builds** run the formula's code with the subset of Ruby the interpreter
  covers: everything homebrew-core formulae call on themselves, on constants, on their
  paths and on other formulae is checked to exist (see Development), but a construct
  outside it stops the build with `mise-brew can't run …` instead of being skipped.
  The build, `fetch`, `post_install` and `test` phases run in Homebrew's sandbox
  with Homebrew's rules: Seatbelt through `sandbox-exec` on macOS, Landlock (plus a
  seccomp filter for network denial on kernels without Landlock networking) on Linux,
  as `mise exec --deny-*` does. `.rb` files and URLs are refused, as current Homebrew
  does. On macOS, install names are fixed up with a port of `fix_dynamic_linkage`
  that has not seen as much use as Homebrew's (CI checks it on a built dylib and
  program), and the sandbox and source builds are exercised only by CI on macOS runners.
- **mise install behaviour** for bottles: `--ignore-dependencies`, `--skip-post-install`
  and `--keep-tmp` only apply to source builds; cask dirs other than `--appdir`,
  `--language`, `--no-binaries` are warned about; `--adopt` needs the cask recorded in
  mise config (it is ignored with `--no-record`); quarantine is off by default
  (`--quarantine` sets it afterwards).
- **Bottles**: `brew bottle` relocates text in mise-brew and ELF run paths/interpreters
  in place; a run path that grows (the placeholder is shorter than most prefixes) needs
  the `patchelf` program, which installing a local bottle file
  (`brew install ./x--1.0.….bottle.tar.gz`) installs when needed (Homebrew has patchelf.rb
  built in). A local bottle is poured by mise-brew itself and declared in mise config;
  build-prefix relocation replaces C strings but not prefixes split across `movabs`
  operands.
- **Developer commands**: `ruby`/`irb` run on mise-brew's interpreter with the formula
  runtime in place of Homebrew's libraries (`"jq".f`, `Formula[]`, `Pathname`, `ENV`),
  not with Homebrew's own classes or gems. `livecheck` runs each formula's or cask's
  livecheck block and Homebrew's strategies on the interpreter (`ExtractPlist`, which
  unpacks macOS apps, is not ported). Commands that edit formulae (`bump-revision`,
  `bottle --merge --write`, `create`, the `bump-*-pr` commands) need the tap checked out
  under `Library/Taps`; `bump-formula-pr`/`bump-cask-pr` tap `homebrew/core` or
  `homebrew/cask` there when they must, as Homebrew does. `audit` has no RuboCop part
  (`--skip-style` is implied, `--fix` corrects nothing), and the self-submission checks
  need Homebrew's CI. `lgtm` skips `typecheck` and `style`, and outside a tap it would
  run `brew tests`, which needs Ruby. `bump-cask-pr` skips `brew style --fix`. Where
  Homebrew's `add_stanza` would insert a stanza inside a multi-line literal (a
  `license` array with comments) mise-brew puts it after the literal.
  `style`, `rubocop`, `typecheck`, `tests`, `update-test`, `vendor-gems`, `prof`,
  `debugger`, `rubydoc` and `update-portable-ruby` run RuboCop, Sorbet, Homebrew's own
  Ruby test suite or its Ruby, so they can't exist without Ruby. Homebrew's own CI,
  release and API publishing (`pr-*`, `test-bot`, `generate-*`, `determine-test-runners`,
  `dispatch-build-bottle`, `release`, `cask-ci`, `advisory-match`, `contributions`,
  `formula-analytics`, `update-sponsors`/`-maintainers`/`-license-data`, and `bump`'s
  `--prepare-prs`/`--commit-pr-from`/`--sign-pr`) are not part of mise-brew.
- **No git checkout**: taps are read from GitHub (and cached), not cloned, and mise only
  supports GitHub taps. A tap that exists under `Library/Taps` (made by `brew tap-new`,
  `brew extract` or `brew version-install`, or cloned there) is read from that directory
  instead; its formulae are built from source and, unless the clone's origin is on
  GitHub, not recorded in mise config. `brew --repository TAP` prints that path. `edit`
  opens a downloaded copy that does not affect installs.
- **Ruby beyond the interpreter**: gems, `ObjectSpace`, refinements, `BEGIN`/`END`,
  `eval` of code built at run time beyond simple strings, and in Brewfiles standard
  libraries other than `json` (formula code has the ones listed under `install -s`).
  In a Brewfile such parts are reported and the result is marked incomplete. A class a Brewfile defines is named `Foo`; under Homebrew it is
  `#<Class:0x…>::Foo`, because Homebrew evaluates the Brewfile inside an object.
- **`reinstall --cask`** can put back the files the cask's `uninstall` stanza and mise's
  record point at, but not the effects of its scripts, `launchctl`, `pkgutil` or `trash`
  steps.

## Development

```sh
mise run test    # go vet + go test ./...
mise run build   # bin/brew
```

The tests use a temporary prefix, `HOME` and a stub `mise`, so they never touch
`/opt/homebrew` or your config. See [CONTRIBUTING.md](CONTRIBUTING.md) for the code
layout.

`test/homebrew/run.sh` checks mise-brew against Homebrew itself: it runs Homebrew's own
RSpec files (`bundle/dsl_spec.rb`, `bundle/brewfile_spec.rb`, `version_spec.rb`,
`pkg_version_spec.rb`) against the Go code; evaluates a corpus of Brewfiles and version
pairs with Homebrew's real `Bundle::Dsl` and `Version` and with mise-brew, expecting
identical results; and evaluates every homebrew-core formula and homebrew-cask cask with
mise-brew's Formula and Cask DSL, comparing the result with the formula and cask API
Homebrew publishes (for arm64 macOS and its Linux and Intel variations, at the commit
the API was generated from); and loads every homebrew-core formula into the build
runtime, as on Linux and as on macOS, checking that what its `install`, `test` and
`post_install` code uses exists. It needs Ruby and network access, and is the only thing
in the repository that runs Ruby. See [test/homebrew/README.md](test/homebrew/README.md).

`test/source-builds.sh` builds formulae from source in a throwaway prefix with Ruby
hidden from `PATH`, runs their `brew test`, checks what the binaries link to (`otool` on
macOS, `readelf`/`ldd` on Linux) and uninstalls them; CI runs it on both.

## License

[MIT](LICENSE)
