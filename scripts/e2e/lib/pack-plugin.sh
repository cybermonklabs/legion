#!/usr/bin/env bash
set -euo pipefail

me=pack-plugin
refuse() {
  echo "$me: $*" >&2
  echo "usage: $0 <pi-envoy|pi-dispatch|pi-legion> <out dir> [--daemon-contract <n>]" >&2
  exit 2
}

[ $# -eq 2 ] || [ $# -eq 4 ] || refuse "expected two arguments, the package to pack (pi-envoy, pi-dispatch or pi-legion) and the directory the tarball is written to, and optionally --daemon-contract <n> after them"
package=$1
case "$package" in
pi-envoy | pi-legion) parent=packages ;;
pi-dispatch) parent=plugins ;;
*) refuse "'$package' is not a plugin this checkout packs; the first argument is pi-envoy, pi-dispatch or pi-legion" ;;
esac
declared=
if [ $# -eq 4 ]; then
  [ "$3" = --daemon-contract ] || refuse "'$3' is no option of this script; the one it takes, after the two arguments, is --daemon-contract <n>"
  [ "$package" = pi-legion ] || refuse "--daemon-contract is for pi-legion alone: $package speaks no daemon API contract"
  [[ $4 =~ ^[1-9][0-9]*$ ]] || refuse "--daemon-contract takes a positive integer, and '$4' is not one"
  declared=$4
fi
out=$(realpath -m -- "$2")
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
case "$out/" in
"$root"/*) refuse "<out dir> $out is inside the checkout $root, where jj would snapshot the tarball" ;;
esac
mkdir -p "$out"
if compgen -G "$out/*.tgz" >/dev/null; then
  refuse "<out dir> $out already holds a tarball, so the one this run packs could not be told apart"
fi

src=$root/$parent/$package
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
  find -P "$work" -type d ! -perm -u=w -exec chmod u+w -- {} + || true
  rm -rf "$work" || true
  exit "$st"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
trap '' PIPE

stage=$work/stage
staged=$stage/$parent/$package
list_stage() {
  echo "$me: a staging step failed with status $?; the stage holds:" >&2
  ls -la "$stage" >&2 || true
  ls -la "$stage/$parent" >&2 || true
}
trap list_stage ERR
mkdir -p "$staged"
shopt -s nullglob dotglob
for path in "$root"/*; do
  [ "${path##*/}" = "$parent" ] || ln -s "$path" "$stage/${path##*/}"
done
for path in "$root/$parent"/*; do
  [ "${path##*/}" = "$package" ] || ln -s "$path" "$stage/$parent/${path##*/}"
done
for path in "$src"/*; do
  case "${path##*/}" in
  dist | node_modules | package.json) ;;
  *) cp -a "$path" "$staged/" ;;
  esac
done
if [ "$package" = pi-dispatch ]; then
  find -P "$staged/bin" -maxdepth 1 -name dispatch -type f -exec chmod u+w -- {} +
fi
shopt -u nullglob dotglob
trap - ERR

entry=$(jq -r 'if (.omp.extensions | length) == 1 then .omp.extensions[0] else empty end' "$manifest")
case "$entry" in
extensions/*.ts | src/*.ts) entry=${entry##*/} && entry=${entry%.ts} ;;
*) refuse "$manifest names omp.extensions $(jq -c '.omp.extensions' "$manifest"); the committed list is one source entry, extensions/<entry>.ts or src/<entry>.ts" ;;
esac
filter='.omp.extensions = [$bundle]'
contract=null
if [ "$package" = pi-legion ]; then
  contract=${declared:-$(bash "$root/scripts/daemon-contract.sh")}
  filter="$filter | .legion.daemonApiVersion = \$contract"
fi
jq --arg bundle "dist/$entry.js" --argjson contract "$contract" "$filter" "$manifest" >"$staged/package.json"
trap list_stage ERR
bun "$root/scripts/bundled-dependencies.ts" --stage "$src" "$staged"
trap - ERR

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
