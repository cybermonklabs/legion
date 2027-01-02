#!/usr/bin/env bash
# go-side.sh <checkout> <editor rows.jsonl> <out.jsonl>: adds what Go (PROBE_BINARY) reads and writes, and the editor's reading of Go's text.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
checkout=$(realpath "$1") in=$(realpath "$2") out=$(realpath -m "$3")
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
(cd "$checkout/packages/envoy/internal/dispatch/pmdoc" && ZZ_IN=$in ZZ_OUT=$work/2 "$PROBE_BINARY" -test.run '^TestZZProbe$' -test.timeout=0 > "$work/log" 2>&1) || { tail -5 "$work/log"; exit 1; }
bun "$here/read-go-text.ts" "$checkout" "$work/2" "$out"
