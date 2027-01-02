#!/usr/bin/env bash
set -euo pipefail

pmdoc=$1/packages/envoy/internal/dispatch/pmdoc output=$2
mkdir -p "$output/gen" "$output/schema" "$output/testdata"
(cd "$pmdoc/gen" && NODE_ENV=production bun build differential.ts --target=bun --outfile "$output/gen/editor.js" >&2)
cp "$pmdoc/schema/blocks.json" "$output/schema/"
cp -R "$pmdoc/testdata/corpus" "$pmdoc/testdata/diffcorpus" "$output/testdata/"
