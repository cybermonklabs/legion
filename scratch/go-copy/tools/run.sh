#!/usr/bin/env bash
# run.sh <checkout> <page|headless> <in.jsonl> <out.jsonl>
# <checkout> has its node_modules. Each line of <in.jsonl> is {"id", "md"}, or {"id", "md": "", "doc"} for a document that no text gives.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
checkout=$(realpath "$1") writer=$2 in=$(realpath "$3") out=$(realpath -m "$4")
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
pmdoc=$checkout/packages/envoy/internal/dispatch/pmdoc
binary=${PROBE_BINARY:-$work/pmdoc.test}
if [[ ! -x $binary ]]; then
  jq -n --arg at "$pmdoc/zz_probe_test.go" --arg from "$here/zz_probe_test.go.txt" '{Replace: {($at): $from}}' > "$work/overlay.json"
  (cd "$pmdoc" && GOWORK=off GOFLAGS=-p=2 go test -tags testhooks -overlay "$work/overlay.json" -c -o "$binary" .)
fi
time bun "$here/write.ts" "$checkout" "$writer" "$in" "$work/1"
(cd "$pmdoc" && ZZ_IN=$work/1 ZZ_OUT=$work/2 "$binary" -test.run '^TestZZProbe$' -test.timeout=0 > "$work/log" 2>&1) || { tail -5 "$work/log"; exit 1; }
bun "$here/read-go-text.ts" "$checkout" "$work/2" "$out"
