#!/usr/bin/env bash
# full.sh <head checkout> <base checkout or -> <texts.jsonl> <out dir> <texts in one part> <parts at one time>
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
head=$1 base=$2 texts=$3 out=$4 size=$5 jobs=$6
mkdir -p "$out/parts"
install() { (cd "$1" && { if [ -x /work/bin/rt-npm-cache ]; then /work/bin/rt-npm-cache bun install --frozen-lockfile; else bun install --frozen-lockfile; fi; } > "$out/install.$2.log" 2>&1) || { tail -30 "$out/install.$2.log"; exit 1; }; }
install "$head" head
[ "$base" = - ] || install "$base" base
pmdoc=$head/packages/envoy/internal/dispatch/pmdoc
printf '{"Replace":{"%s":"%s"}}' "$pmdoc/zz_probe_test.go" "$here/zz_probe_test.go.txt" > "$out/overlay.json"
export PROBE_BINARY=$out/pmdoc.test
(cd "$pmdoc" && GOWORK=off go test -tags testhooks -overlay "$out/overlay.json" -c -o "$PROBE_BINARY" .)
split -l "$size" -d -a 4 "$texts" "$out/parts/in."
one() {
  local side=$1 checkout=$2 part=$3
  bash "$here/run.sh" "$checkout" page "$part" "${part/in./$side.}" || { echo "part $part of $side failed"; return 1; }
}
export -f one
export here
list=$(for part in "$out"/parts/in.*; do echo "head $head $part"; [ "$base" = - ] || echo "base $base $part"; done)
echo "$list" | wc -l
xargs -P "$jobs" -L 1 bash -c 'one "$@"' _ <<< "$list"
cat "$out"/parts/head.* > "$out/head.jsonl"
wc -l "$texts" "$out/head.jsonl"
if [ "$base" != - ]; then
  cat "$out"/parts/base.* > "$out/base.jsonl"
  echo "== base"; python3 "$here/judge.py" "$out/base.jsonl"
  echo "== head against base"; python3 "$here/judge.py" "$out/head.jsonl" "$out/base.jsonl" > "$out/judged.txt"
  grep -c "^changed:" "$out/judged.txt" || true
  grep "^changed:\|^stored at" "$out/judged.txt" | head -60 || true
  grep -v "^changed:\|^stored at" "$out/judged.txt"
fi
rm -rf "$out/parts" "$PROBE_BINARY"
gzip "$out"/*.jsonl
ls -la "$out"
