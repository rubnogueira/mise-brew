#!/usr/bin/env bash
# Builds formulae from source with mise-brew (no Ruby anywhere), runs their
# `brew test`, and checks what the built binaries link to, in a throwaway
# prefix and mise home. CI runs it on macOS and on Linux.
#
#   test/source-builds.sh            # hello (autotools) and jq (+ oniguruma)
#   test/source-builds.sh fzf ...    # other formulae as well
set -Eeuo pipefail
# name the failing command in the job's annotations
trap 'echo "::error file=test/source-builds.sh,line=$LINENO::source-builds.sh failed at line $LINENO: $BASH_COMMAND"' ERR

root=$(cd "$(dirname "$0")/.." && pwd)
tmp=${TMPDIR:-/tmp}
# macOS's TMPDIR ends in /: a // in the prefix would never match the clean
# paths mise-brew writes into binaries
work=$(mktemp -d "${tmp%/}/mise-brew-source-builds.XXXXXX")
export MISE_DATA_DIR=$work/data MISE_CONFIG_DIR=$work/config MISE_CACHE_DIR=$work/cache MISE_STATE_DIR=$work/state
export MISE_GLOBAL_CONFIG_FILE=$work/config/config.toml MISE_YES=1
export MISEBREW_PREFIX=$work/prefix MISEBREW_REPOSITORY=$work/prefix/Homebrew
mkdir -p "$MISE_CONFIG_DIR"
command -v mise >/dev/null || { echo "source-builds.sh: mise is needed" >&2; exit 1; }
if command -v ruby >/dev/null; then
  # nothing here may run it: hide it
  mkdir -p "$work/noruby"
  for r in ruby irb gem; do printf '#!/bin/sh\necho "%s was run" >&2; exit 99\n' "$r" >"$work/noruby/$r"; chmod +x "$work/noruby/$r"; done
  export PATH=$work/noruby:$PATH
fi

(cd "$root" && go build -o "$work/brew" ./cmd/brew)
brew=$work/brew
step() { printf '\n== %s\n' "$*"; }

formulae=(hello jq "$@")
step "brew update"
"$brew" update

step "brew install --build-from-source ${formulae[*]}"
"$brew" install --build-from-source "${formulae[@]}"

step "brew test ${formulae[*]}"
"$brew" test "${formulae[@]}"

step "jq links to the prefix's oniguruma, by its opt path"
jq_bin=$MISEBREW_PREFIX/opt/jq/bin/jq
if [[ $(uname) == Darwin ]]; then
  otool -L "$jq_bin"
  # what jq names libonig by is the install ID mise gave the poured bottle;
  # put both in the job's annotations, which outlive the log's tail
  onig_id=$(otool -D "$MISEBREW_PREFIX/opt/oniguruma/lib/libonig.dylib" | tail -1)
  echo "::notice title=jq linkage::bin/jq: $(otool -L "$jq_bin" | tail -n +2 | awk '{print $1}' | tr '\n' ' ')| libonig ID: $onig_id"
  otool -L "$jq_bin" | grep -q "$MISEBREW_PREFIX/opt/oniguruma/lib/libonig"
  # Keg#fix_dynamic_linkage keeps absolute names outside the build directory,
  # so bin/jq names libjq by the Cellar path libtool linked it with
  otool -L "$jq_bin" | grep -Eq "$MISEBREW_PREFIX/(Cellar/jq/[^/]+|opt/jq)/lib/libjq|@rpath/libjq"
  ! otool -L "$jq_bin" | grep -Eq "$work/tmp|/private/tmp/"
  otool -D "$MISEBREW_PREFIX/opt/jq/lib/libjq.dylib" | tail -1 | grep -q "$MISEBREW_PREFIX/opt/jq/lib/libjq"
  codesign --verify "$jq_bin"
else
  readelf -d "$jq_bin" | grep -E 'RUNPATH|RPATH'
  readelf -d "$jq_bin" | grep -E 'RUNPATH|RPATH' | grep -q "$MISEBREW_PREFIX"
  ldd "$jq_bin" | grep onig | grep -q "$MISEBREW_PREFIX"
fi
echo '{"a":[1,2]}' | "$jq_bin" -c '.a | map(. * 2)'

step "brew list and the receipts"
"$brew" list --versions "${formulae[@]}"
grep -q '"built_as_bottle": false' "$MISEBREW_PREFIX/opt/jq/INSTALL_RECEIPT.json"
grep -q '"poured_from_bottle": false' "$MISEBREW_PREFIX/opt/jq/INSTALL_RECEIPT.json"

step "brew uninstall and autoremove"
"$brew" uninstall "${formulae[@]}"
"$brew" autoremove
[[ ! -e $MISEBREW_PREFIX/opt/jq ]]

rm -rf "$work"
step "ok"
