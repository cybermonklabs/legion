#!/usr/bin/env bash
# people-losscipher-refgen.sh: the generated reference and the refusals of the broker, against the committed ones
set -uo pipefail; bad=0; d=$(mktemp -d)
cd packages/envoy
go run ./cmd/cipher-refgen --refusals ../.. >"$d/r.json"; echo "REFUSALS_EXIT $?"
cmp "$d/r.json" cmd/cipher-refgen/testdata/refusals.json || { diff -u cmd/cipher-refgen/testdata/refusals.json "$d/r.json" | head -60; bad=1; }
go run ./cmd/cipher-refgen ../.. "$d/pages" || { mkdir -p "$d/pages"; go run ./cmd/cipher-refgen ../.. "$d/pages"; }; echo "PAGES_EXIT $?"
grep -rn -A34 'POST /v1/access-losses' "$d/pages" | cut -d: -f2- | cut -c1-260 | head -60
echo "REFGEN_BAD $bad"; exit $bad
