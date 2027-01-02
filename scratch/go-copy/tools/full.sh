#!/usr/bin/env bash
# full.sh <head checkout> <base checkout> <texts dir> <out dir> [parts]: every text read and written by the Go code of both checkouts, beside the editor of the head, and what judge.py says.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
head=$(realpath "$1") base=$(realpath "$2") texts=$(realpath "$3") out=$(realpath -m "$4") parts=${5:-12}
mkdir -p "$out" "$out/work"
binary() {
  local pmdoc=$1/packages/envoy/internal/dispatch/pmdoc
  jq -n --arg at "$pmdoc/zz_probe_test.go" --arg from "$here/zz_probe_test.go.txt" '{Replace: {($at): $from}}' > "$out/work/$2.json"
  (cd "$pmdoc" && GOWORK=off go test -tags testhooks -overlay "$out/work/$2.json" -c -o "$out/work/$2.test" .)
}
binary "$head" head
binary "$base" base
for file in "$texts"/*.jsonl; do
  name=$(basename "$file" .jsonl)
  split -n "r/$parts" -d -a 2 --additional-suffix=.in "$file" "$out/work/$name."
done
one() {
  local in=$1 stem=${1%.in}
  [[ -s $in ]] || return 0
  bun "$here/write.ts" "$head" page "$in" "$stem.ed" > "$stem.log" 2>&1
  PROBE_BINARY=$out/work/base.test bash "$here/go-side.sh" "$head" "$stem.ed" "$stem.base" >> "$stem.log" 2>&1
  PROBE_BINARY=$out/work/head.test bash "$here/go-side.sh" "$head" "$stem.ed" "$stem.head" >> "$stem.log" 2>&1
  rm "$stem.ed"
}
export -f one
export here head base out
ls "$out"/work/*.in | xargs -P "$parts" -I{} bash -euo pipefail -c 'one {} || { echo "failed: {}"; tail -5 "$(echo {} | sed s/.in$/.log/)"; exit 1; }'
mkdir -p "$out/rows"
for file in "$texts"/*.jsonl; do
  name=$(basename "$file" .jsonl)
  cat "$out"/work/"$name".*.base > "$out/rows/$name.base.jsonl"
  cat "$out"/work/"$name".*.head > "$out/rows/$name.head.jsonl"
  echo "== $name: $(wc -l < "$file") texts, $(wc -l < "$out/rows/$name.base.jsonl") at the base, $(wc -l < "$out/rows/$name.head.jsonl") at the head"
  python3 "$here/judge.py" "$out/rows/$name.head.jsonl" "$out/rows/$name.base.jsonl" | tee "$out/$name.judged" | grep -v '^changed\|^stored at\|^shown other' || true
done
rm -rf "$out/work"
gzip -f "$out"/rows/*.head.jsonl
xz -T0 -2 -f "$out"/rows/*.base.jsonl
