#!/usr/bin/env bash
# port.sh <src mutant dir> <dest dir>: applies each r3 mutant's diffs to copies of the files at the head in $T/fullclone,
# writes <dest>/<m>/overlay.json naming each copy, and reports which apply cleanly.
set -uo pipefail
T=/legion/scratch/tmp/infra9586-tester; F=$T/fullclone; SRCM=$1; DEST=$2
for d in "$SRCM"/*/; do
  m=$(basename "$d"); out=$DEST/$m; rm -rf "$out"; mkdir -p "$out/tree"
  ok=yes; repl=""
  for diff in "$d"*.diff; do
    [ -e "$diff" ] || continue
    path=$(grep -m1 '^+++ b/' "$diff" | sed 's|^+++ b/||')
    [ -f "$F/$path" ] || { echo "$m: $path missing at the head"; ok=no; continue; }
    mkdir -p "$out/tree/$(dirname "$path")"; cp "$F/$path" "$out/tree/$path"
    if ! patch -s -p1 -d "$out/tree" --no-backup-if-mismatch -r - <"$diff" >"$out/patch.log" 2>&1; then ok=no; echo "$m: $(basename "$diff") does not apply: $(head -3 "$out/patch.log" | tr '\n' ' ')"; fi
    repl="$repl\"$F/$path\":\"$out/tree/$path\","
  done
  for f in "$d"*_test.go; do [ -e "$f" ] || continue; done
  printf '{"Replace":{%s}}\n' "${repl%,}" >"$out/overlay.json"
  echo "$m: applies=$ok"
done
