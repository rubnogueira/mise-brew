# Checking mise-brew against Homebrew

`run.sh` tests mise-brew's Go code against Homebrew itself, at the commit in
`HOMEBREW_REF`. Homebrew's sources are fetched into `~/.cache/mise-brew-conformance`
(a sparse checkout of only the files used) along with RSpec. Ruby 3.4 is needed for
this check, and only for it.

```sh
test/homebrew/run.sh                    # everything
test/homebrew/run.sh --format doc       # extra arguments go to rspec
HOMEBREW_REF=master test/homebrew/run.sh
```

It has five parts.

## Homebrew's specs, unchanged

Homebrew's own RSpec files run with `shim/` on the load path in place of Homebrew's
classes:

| Spec | Runs against |
| --- | --- |
| `test/bundle/dsl_spec.rb` | the Brewfile evaluator (`internal/brewfile`) |
| `test/bundle/brewfile_spec.rb` | `brewfile.Path` (`--file`, `--global`, `HOMEBREW_BUNDLE_FILE*`) |
| `test/version_spec.rb` | `version.Compare` |
| `test/pkg_version_spec.rb` | `version.SplitRevision` and `version.Compare` |

The shim forwards each call to `helper/` (a small Go program around those
packages) and returns Ruby values, with symbols kept as symbols. The spec's mocks of
`ENV`, `File` and `Dir` reach the Go code through callbacks. Each example ends up:

- **passed**: mise-brew does what Homebrew's spec expects;
- **failed**: it does not;
- **pending**: the example uses Homebrew API mise-brew has no equivalent of (for
  example `Version#major`, or detecting a version from a URL), or it never reached
  mise-brew's code, so passing would only prove the shim works.

The rest of Homebrew's suite (`test/cmd/*` and so on) builds Homebrew's Ruby objects
and mocks its internals, so it cannot run against another program.

## Homebrew's code as the oracle

`oracle/` loads Homebrew's real `bundle/dsl.rb`, its bundle extensions and
`version.rb`, and compares them with mise-brew:

- every Brewfile in `brewfiles/` and `internal/brewfile/testdata/eval` must produce the
  same entries, options and `cask_args`, or the same error message. This runs once as on
  x86_64 Linux and once as on an arm64 Mac with macOS 15 (`OS`, `Hardware::CPU`,
  `MacOS.version` and `RUBY_PLATFORM` are set for the platform; the rest is real Ruby);
- `Version#<=>` and `version.Compare` must agree on every pair of the versions in
  `version_oracle_spec.rb`.

A Brewfile's first line can restrict it: `# oracle: macos`, `# oracle: linux`, or
`# oracle: skip (reason)` for a deliberate difference, which is then only checked to
evaluate. The one difference the oracle ignores is the name of a class a Brewfile
defines (Homebrew: `#<Class:0x…>::Foo`, mise-brew: `Foo`).

To add a case, drop a Brewfile into `brewfiles/` (one per error, since an error stops
the Brewfile) and run `run.sh`.

## Homebrew's formula and cask API as the oracle

Homebrew publishes every homebrew-core formula and homebrew-cask cask as JSON
(`formulae.brew.sh/api/formula.json`, `cask.json`), generated on arm64 macOS from the
tap commit recorded in each entry's `tap_git_head`. `run.sh` downloads both, fetches the
taps at those commits and runs `TestFormulaAPI` and `TestCaskAPI`
(`internal/brewfile/*_api_test.go`): each file is evaluated by mise-brew's Formula or
Cask DSL and compared field by field with the API, for the base platform and for each
platform Homebrew records in `variations` (x86_64 and arm64 Linux, Intel macOS; for casks
also other macOS versions). Homebrew only works out variations for files with `on_*`
blocks (or `clang_build_version` checks), so the others are compared on the base
platform only. The few known differences in how the API was generated are listed in
the tests (`patchVariationQuirks`, and `head_dependencies` that a platform without them
inherits from the base).

`TestFormulaBuildCoverage` (`internal/brewfile/formula_build_coverage_test.go`) then
loads every formula into the build runtime (`formula_build.rb`), once as on Linux and
once as on macOS, and checks that what its `install`, `test` and `post_install` code
uses exists there (`fetch` too, for formulae with one): each method it calls on itself, each constant it names, each method
it calls on a constant (`ENV.cflags`, `MacOS.sdk_path`, `Utils::Git.version`), on one of
its paths (`bin/"tool"`, `prefix.join(…)`) or on another formula (`Formula["x"]`).
Something needed only on one platform (inside `if OS.mac?`) counts as present when that
platform has it. There are no known gaps.

## Homebrew's `Utils::AST`

`brew bump-formula-pr`, `bump-cask-pr` and `bump-python-resources-pr` edit formula and
cask files through `Utils::AST` (RuboCop's parser and `TreeRewriter`); mise-brew has a
source-preserving editor of its own (`internal/cli/rbedit*.go`). `ast/reference.rb`
loads Homebrew's `utils/ast.rb` with the `rubocop-ast` gem and makes the bump commands'
edits (url, sha256, mirrors, version, revision, resources, cask versions and checksums,
arch splits) on every homebrew-core formula and homebrew-cask cask;
`TestASTConformance` makes the same edits with mise-brew's editor and compares the
files byte for byte. Where Homebrew's `add_stanza` writes a stanza into a multi-line
literal (invalid Ruby), that edit is not compared.
