#!/usr/bin/env bash
set -euo pipefail

usage='usage: lake-build.sh --package <package> --lake <lake> --row <row> --out <file> -- <file of the package>...'
package='' lake='' row='' out=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --package) package=${2:?$usage}; shift 2 ;;
    --lake) lake=${2:?$usage}; shift 2 ;;
    --row) row=${2:?$usage}; shift 2 ;;
    --out) out=${2:?$usage}; shift 2 ;;
    --) shift; break ;;
    *) echo "$usage" >&2; exit 2 ;;
  esac
done
[ -n "$package" ] && [ -n "$lake" ] && [ -n "$row" ] && [ -n "$out" ] && [ "$#" -gt 0 ] || { echo "$usage" >&2; exit 2; }

scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
project=$scratch/project
for file in "$@"; do
  relative=${file#"$package"/}
  [ "$relative" != "$file" ] || { echo "lake-build.sh: $file is not a file of $package" >&2; exit 2; }
  mkdir -p "$project/$(dirname "$relative")"
  cp -L "$file" "$project/$relative"
done

read -r _ version _ < "$row"
pin=$(< "$project/lean-toolchain")
if [ "$pin" != "leanprover/lean4:v$version" ]; then
  echo "$package/lean-toolchain names $pin, and the declared Lean toolchain is $version (.github/ci-tools.yaml's lean rows): move them together" >&2
  exit 1
fi

bin=$(cd "$(dirname "$lake")" && pwd)
mkdir "$scratch/home"
if ! (cd "$project" && HOME=$scratch/home PATH=$bin:$PATH lake build) > "$scratch/log" 2>&1; then
  cat "$scratch/log" >&2
  echo "lake build failed in $package; its log is above" >&2
  exit 1
fi
cp "$scratch/log" "$out"
