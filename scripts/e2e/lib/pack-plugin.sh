#!/usr/bin/env bash
set -euo pipefail

me=pack-plugin
refuse() {
  echo "$me: $*" >&2
  echo "usage: $0 <pi-envoy|pi-legion> <out dir>" >&2
  exit 2
}

[ $# -eq 2 ] || refuse "expected two arguments, the package to pack (pi-envoy or pi-legion) and the directory the tarball is written to"
package=$1
case "$package" in
pi-envoy | pi-legion) ;;
*) refuse "'$package' is not a plugin this checkout packs; the first argument is pi-envoy or pi-legion" ;;
esac
out=$(realpath -m -- "$2")
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
case "$out/" in
"$root"/*) refuse "<out dir> $out is inside the checkout $root, where jj would snapshot the tarball" ;;
esac
mkdir -p "$out"
if compgen -G "$out/*.tgz" >/dev/null; then
  refuse "<out dir> $out already holds a tarball, so the one this run packs could not be told apart"
fi

if [ -n "${ENVOY_PAIR:-}" ]; then
  pair=$root/scripts/e2e/testdata/envoy-pair
  case "$ENVOY_PAIR/$package" in
  */pi-legion | old/pi-envoy) cp "$pair/image-$package.tgz" "$out/$package.tgz" ;;
  i11/pi-envoy | new12/pi-envoy)
    t=$(mktemp -d)
    curl --retry 3 --retry-all-errors --max-time 60 -fsSL -o "$t/plugin.tgz" \
      https://github.com/cybermonklabs/legion/releases/download/pi-envoy-v39.0.1/sjawhar-pi-envoy-39.0.1.tgz
    printf '%s  %s\n' 881291085ca1ef824941d887faaa559ad9ebf3dcfdef177387eda0ac0425642e "$t/plugin.tgz" | sha256sum --check --strict >&2
    tar -xzf "$t/plugin.tgz" -C "$t"
    if [ "$ENVOY_PAIR" = i11 ]; then
      sed -i -f "$pair/pi-envoy-interface-11.sed" "$t/package/dist/envoy.js"
      printf '%s  %s\n' 74dcecee39215fa334305172ffa278d5d350f9b2bd90e0c272fa6ecf3931853e "$t/package/dist/envoy.js" | sha256sum --check --strict >&2
    fi
    tar -C "$t" -czf "$out/$package.tgz" package
    rm -rf "$t"
    ;;
  *) refuse "ENVOY_PAIR is $ENVOY_PAIR; it is old, i11 or new12" ;;
  esac
  said="$me: ENVOY_PAIR=$ENVOY_PAIR handed out $package $(tar -xOzf "$out/$package.tgz" package/package.json | jq -r .version) interface $(tar -xOzf "$out/$package.tgz" "package/dist/${package#pi-}.js" | grep -oE 'ENVOY_PLUGIN_INTERFACE_VERSION ?= ?[0-9]+' | grep -oE '[0-9]+$' | sort -u | tr '\n' ' ')"
  echo "$said" >&2
  [ ! -d /work/tmp ] || echo "$said" >>/work/tmp/envoy-pair.log
  printf '%s\n' "$out/$package.tgz"
  exit 0
fi

src=$root/packages/$package
manifest=$src/package.json
for modules in "$root/node_modules" "$src/node_modules"; do
  [ -d "$modules" ] || refuse "$modules is missing: run \`bun install --frozen-lockfile\` at the checkout's root $root, then pack again"
done
base=$(realpath -m -- "${TMPDIR:-/tmp}")
while [[ $base == *[?\\]* ]]; do base=$(dirname -- "$base"); done
[ "$base" != / ] || base=/tmp
work=$(mktemp -d "$base/$me.XXXXXXXX")
cleanup() {
  local st=$?
  rm -rf "$work" || true
  exit "$st"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
trap '' PIPE

stage=$work/stage
staged=$stage/packages/$package
list_stage() {
  echo "$me: a staging step failed with status $?; the stage holds:" >&2
  ls -la "$stage" >&2 || true
  ls -la "$stage/packages" >&2 || true
}
trap list_stage ERR
mkdir -p "$staged"
shopt -s nullglob dotglob
for path in "$root"/*; do
  [ "${path##*/}" = packages ] || ln -s "$path" "$stage/${path##*/}"
done
for path in "$root"/packages/*; do
  [ "${path##*/}" = "$package" ] || ln -s "$path" "$stage/packages/${path##*/}"
done
for path in "$src"/*; do
  case "${path##*/}" in
  dist) ;;
  node_modules) ln -s "$path" "$staged/node_modules" ;;
  *) cp -a "$path" "$staged/" ;;
  esac
done
shopt -u nullglob dotglob
trap - ERR

entry=$(jq -r 'if (.omp.extensions | length) == 1 then .omp.extensions[0] else empty end' "$manifest")
case "$entry" in
extensions/*.ts) entry=${entry#extensions/} && entry=${entry%.ts} ;;
*) refuse "$manifest names omp.extensions $(jq -c '.omp.extensions' "$manifest"); the committed list is one source entry, extensions/<entry>.ts" ;;
esac
filter='.omp.extensions = [$bundle]'
contract=null
if [ "$package" = pi-legion ]; then
  contract=$(bash "$root/scripts/daemon-contract.sh")
  filter="$filter | .legion.daemonApiVersion = \$contract"
fi
jq --arg bundle "dist/$entry.js" --argjson contract "$contract" "$filter" "$manifest" >"$staged/package.json"

packed=$work/packed
mkdir "$packed"
(cd "$staged" && bun pm pack --destination "$packed") >&2
tarballs=("$packed"/*.tgz)
if [ "${#tarballs[@]}" != 1 ] || [ ! -f "${tarballs[0]}" ]; then
  echo "$me: bun pm pack left ${#tarballs[@]} entries matching $packed/*.tgz; expected one tarball" >&2
  exit 1
fi
mv -- "${tarballs[0]}" "$out/"
printf '%s\n' "$out/${tarballs[0]##*/}"
