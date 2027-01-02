#!/usr/bin/env bash
set -euo pipefail

state=$1 output=$PWD/$2 bun=$(readlink -f "$3") publisher=$4 install=$5 archives=$6
shift 6
mkdir -p "$output"
cp "$state" "$output/state"
[ "$(cat "$state")" = base ] || exit 0
[ "$archives" = 2 ] || { echo "base-editor-build.sh: the change base's state is base, and $archives of its two archives are there" >&2; exit 1; }

work=$(mktemp -d "$PWD/pmdoc-base-editor.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/root" "$work/bin" "$work/home"
tar -xf "$1" -C "$work/root"
tar -xf "$2" -C "$work/root"
shift 2
chmod -R u+w "$work/root"
gen=$work/root/packages/envoy/internal/dispatch/pmdoc/gen
build=$PWD/packages/envoy/internal/dispatch/pmdoc/gen/editor-build.sh
for file in "$@"; do
  case $file in
    */editor-build.sh) build=$PWD/$file ;;
    *) cp "$file" "$gen/" ;;
  esac
done
while IFS= read -r workspace; do
  mkdir -p "$work/root/$workspace"
done < "$(dirname "$(readlink -f "$install")")/workspaces.txt"
bash "$publisher" publish "$install" "$work/root"

ln -s "$bun" "$work/bin/bun"
PATH="$work/bin:$PATH" HOME=$work/home DO_NOT_TRACK=1 bash "$build" "$work/root" "$output"
