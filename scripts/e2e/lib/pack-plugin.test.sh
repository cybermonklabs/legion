#!/usr/bin/env bash
# The version argument of pack-plugin.sh: the version a pack writes into the staged manifest before
# `bun pm pack` runs the prepack that bundles, so the packed manifest and the bundle, which inlines
# the manifest's version, carry one version. An absent or empty version keeps the checkout's, as a
# build that bun_output's stamp_version_key leaves unstamped, or stamps with an empty value, packs.
# Each case packs pi-envoy, whose bundle inlines the manifest's version under the bundle's
# `// package.json` section as `var version<n> = "<version>";`.
#
# Run from a checkout `bun install --frozen-lockfile` has installed:
#   bash scripts/e2e/lib/pack-plugin.test.sh
# Bazel runs it as //scripts/e2e/lib:pack_plugin_test, in a copy with the install.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
pack=$root/scripts/e2e/lib/pack-plugin.sh
checkout_version=$(jq -er '.version | strings' "$root/packages/pi-envoy/package.json")
work=$(mktemp -d "${TMPDIR:-/tmp}/pack-plugin-test.XXXXXX")
trap 'rm -rf "$work"' EXIT

failed=0
check() {
  if [ "$2" = "$3" ]; then
    echo "PASS: $1"
  else
    printf 'FAIL: %s\n  want: %s\n  got:  %s\n' "$1" "$3" "$2"
    failed=1
  fi
}

# The version the bundle inlined: the one `var version<n>` line of its `// package.json` section.
bundle_version() {
  tar -xzOf "$1" package/dist/envoy.js |
    sed -n '/^\/\/ package\.json$/,/^$/p' |
    sed -n 's/^var version[0-9]* = "\(.*\)";$/\1/p'
}

# packs <case> [<arg>...]: pi-envoy packed with these arguments before the out dir; prints the
# manifest's and the bundle's versions, each on a line, or the pack's status and stderr.
packs() {
  local name=$1 tarball status=0
  shift
  tarball=$(bash "$pack" pi-envoy "$@" "$work/$name" 2>"$work/$name.stderr") || status=$?
  if [ "$status" != 0 ]; then
    printf 'exit %s: %s\n' "$status" "$(cat "$work/$name.stderr")"
    return
  fi
  tar -xzOf "$tarball" package/package.json | jq -r '.version'
  bundle_version "$tarball"
}

check "with no version, the packed manifest and the bundle carry the checkout's version" \
  "$(packs none)" "$checkout_version
$checkout_version"

check "with an empty version, the packed manifest and the bundle carry the checkout's version" \
  "$(packs empty "")" "$checkout_version
$checkout_version"

check "with 9.9.9, the packed manifest and the bundle carry 9.9.9" \
  "$(packs given 9.9.9)" "9.9.9
9.9.9"

status=0
bash "$pack" pi-envoy 9.9.9 "$work/extra" "$work/extra" >"$work/extra.stdout" 2>"$work/extra.stderr" || status=$?
check "a fourth argument is refused, with the usage, before anything is packed" \
  "$status $(cat "$work/extra.stdout")$(cat "$work/extra.stderr")" \
  "2 pack-plugin: expected the package to pack (pi-envoy or pi-legion), an optional version and the directory the tarball is written to
usage: $pack <pi-envoy|pi-legion> [<version>] <out dir>"

exit "$failed"
