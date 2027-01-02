#!/usr/bin/env bash
# prep.sh NUMBER HEAD PATH...: the change of a pull request as plain files for a reader without a shell
set -euo pipefail
number=$1 head=$2; shift 2
repo=$TMPDIR/row3/legion out=$TMPDIR/row3/read/$number
rm -rf "$out"; mkdir -p "$out/head" "$out/base"
base=$(git -C "$repo" merge-base origin/main "$head")
git -C "$repo" diff "$base" "$head" >"$out/change.diff"
git -C "$repo" archive "$head" "$@" | tar -x -C "$out/head"
old=(); for path in "$@"; do ! git -C "$repo" cat-file -e "$base:$path" 2>/dev/null || old+=("$path"); done
[ "${#old[@]}" = 0 ] || git -C "$repo" archive "$base" "${old[@]}" | tar -x -C "$out/base"
printf 'base %s\nhead %s\n' "$base" "$head" >"$out/commits.txt"
wc -l "$out/change.diff"; du -sh "$out"
