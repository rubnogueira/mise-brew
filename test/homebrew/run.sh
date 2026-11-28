#!/usr/bin/env bash
# Runs Homebrew's own RSpec files against mise-brew's Go code (see README.md
# in this directory). Ruby and RSpec are needed for this check only; mise-brew
# itself never runs Ruby.
#
#   test/homebrew/run.sh                 # all specs below, progress output
#   test/homebrew/run.sh --format doc    # extra arguments go to rspec
#   HOMEBREW_REF=master test/homebrew/run.sh   # against another Homebrew commit
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
ref=${HOMEBREW_REF:-$(cat "$here/HOMEBREW_REF")}
cache=${MISEBREW_CONFORMANCE_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/mise-brew-conformance}

# The Homebrew spec files run here, and the Homebrew sources the oracle loads.
specs=(
  Library/Homebrew/test/bundle/dsl_spec.rb
  Library/Homebrew/test/bundle/brewfile_spec.rb
  Library/Homebrew/test/version_spec.rb
  Library/Homebrew/test/pkg_version_spec.rb
)
sources=(
  Library/Homebrew/bundle/dsl.rb
  Library/Homebrew/bundle/extensions/
  Library/Homebrew/bundle/extensions.rb
  Library/Homebrew/bundle/package_type.rb
  Library/Homebrew/extend/blank.rb
  Library/Homebrew/extend/blank/
  Library/Homebrew/extend/enumerable.rb
  Library/Homebrew/extend/enumerable/
  Library/Homebrew/macos_version.rb
  Library/Homebrew/package_constants.rb
  Library/Homebrew/tap_constants.rb
  Library/Homebrew/version.rb
  Library/Homebrew/version/
  Library/Homebrew/utils/ast.rb
  Library/Homebrew/ast_constants.rb
)

command -v ruby >/dev/null || { echo "run.sh: Ruby >= 3.4 is needed for this check" >&2; exit 1; }

brew=$cache/brew
if [[ ! -d $brew/.git ]]; then
  git init -q "$brew"
  git -C "$brew" remote add origin https://github.com/Homebrew/brew.git
fi
git -C "$brew" sparse-checkout set --no-cone "${specs[@]/#//}" "${sources[@]/#//}"
if [[ $(git -C "$brew" rev-parse -q --verify HEAD 2>/dev/null) != "$ref"* ]]; then
  git -C "$brew" fetch -q --depth 1 --filter=blob:none origin "$ref"
  git -C "$brew" checkout -q --detach FETCH_HEAD
fi
echo "Homebrew $(git -C "$brew" rev-parse --short HEAD) ($(git -C "$brew" log -1 --format=%cs))"

export GEM_HOME=$cache/gems GEM_PATH=$cache/gems
if ! "$GEM_HOME/bin/rspec" --version >/dev/null 2>&1; then
  gem install --no-document --silent rspec:3.13.2 sorbet-runtime
fi
if ! ruby -e 'require "rubocop-ast"' >/dev/null 2>&1; then
  gem install --no-document --silent rubocop-ast
fi

export MISEBREW_HB_HELPER=$cache/helper
(cd "$root" && go build -o "$MISEBREW_HB_HELPER" ./test/homebrew/helper)

status=0
echo "== Homebrew specs against mise-brew"
(cd "$brew" && "$GEM_HOME/bin/rspec" -I "$here/shim/lib" --require "$here/shim/spec_helper.rb" \
  "${specs[@]}" "$@") || status=$?

# Homebrew's real Bundle::Dsl (its Ruby source, run by Ruby) and mise-brew's
# evaluator on the same Brewfiles, as on Linux and on macOS.
for platform in linux-x86_64 macos-arm64-15.1; do
  echo "== Homebrew's own Bundle::Dsl and Version against mise-brew ($platform)"
  (cd "$root/internal/brewfile" && MISEBREW_HB_BREW=$brew MISEBREW_HB_PLATFORM=$platform \
    MISEBREW_HB_BREWFILES="$root/internal/brewfile/testdata/eval:$here/brewfiles" \
    "$GEM_HOME/bin/rspec" --require "$here/oracle/spec_helper.rb" "$here/oracle/dsl_oracle_spec.rb" \
    "$here/oracle/version_oracle_spec.rb" "$@") || status=$?
done
# Every homebrew-core formula, evaluated by mise-brew's Formula DSL, against
# the formula API Homebrew publishes (arm64 macOS, plus the Linux and Intel
# variations), at the homebrew-core commit that API was generated from.
echo "== homebrew-core formulae against Homebrew's formula API"
api=$cache/formula.json
if [[ ! -s $api || -n $(find "$api" -mmin +1440 2>/dev/null) ]]; then
  curl -fsSL -o "$api.tmp" https://formulae.brew.sh/api/formula.json && mv "$api.tmp" "$api"
fi
core_ref=$(ruby -rjson -e 'puts JSON.parse(File.read(ARGV[0])).first["tap_git_head"]' "$api")
core=$cache/homebrew-core-$core_ref
if [[ ! -d $core/Formula ]]; then
  rm -rf "$cache"/homebrew-core-*
  mkdir -p "$core"
  curl -fsSL "https://codeload.github.com/Homebrew/homebrew-core/tar.gz/$core_ref" | tar xz -C "$core" --strip-components 1
fi
(cd "$root" && MISEBREW_CORE_TAP=$core MISEBREW_FORMULA_JSON=$api \
  go test ./internal/brewfile -run TestFormulaAPI -count=1 -timeout 3600s) || status=$?

# Every method and constant those formulae's install, test and post_install
# code uses on itself must exist in mise-brew's build runtime.
echo "== homebrew-core install/test code against mise-brew's build runtime"
(cd "$root" && MISEBREW_CORE_TAP=$core \
  go test ./internal/brewfile -run TestFormulaBuildCoverage -count=1 -timeout 3600s) || status=$?

# The same for every homebrew-cask cask and Homebrew's cask API.
echo "== homebrew-cask casks against Homebrew's cask API"
capi=$cache/cask.json
if [[ ! -s $capi || -n $(find "$capi" -mmin +1440 2>/dev/null) ]]; then
  curl -fsSL -o "$capi.tmp" https://formulae.brew.sh/api/cask.json && mv "$capi.tmp" "$capi"
fi
cask_ref=$(ruby -rjson -e 'puts JSON.parse(File.read(ARGV[0])).first["tap_git_head"]' "$capi")
casks=$cache/homebrew-cask-$cask_ref
if [[ ! -d $casks/Casks ]]; then
  rm -rf "$cache"/homebrew-cask-*
  mkdir -p "$casks"
  curl -fsSL "https://codeload.github.com/Homebrew/homebrew-cask/tar.gz/$cask_ref" | tar xz -C "$casks" --strip-components 1
fi
(cd "$root" && MISEBREW_CASK_TAP=$casks MISEBREW_CASK_JSON=$capi \
  go test ./internal/brewfile -run TestCaskAPI -count=1 -timeout 3600s) || status=$?

# Homebrew's own Utils::AST (with the rubocop-ast gem) and mise-brew's
# formula/cask editor making the bump commands' edits on every formula and cask.
echo "== Homebrew's Utils::AST against mise-brew's formula and cask editor"
astdir=$(mktemp -d)
find "$core/Formula" -name '*.rb' | sort >"$astdir/formulae"
find "$casks/Casks" -name '*.rb' | sort >"$astdir/casks"
ruby "$here/ast/reference.rb" "$brew" "$astdir/formulae" "$astdir/casks" >"$astdir/reference.json" &&
  (cd "$root" && MISEBREW_AST_REFERENCE=$astdir/reference.json \
    go test ./internal/cli -run TestASTConformance -count=1 -timeout 3600s) || status=$?
rm -rf "$astdir"
exit $status
