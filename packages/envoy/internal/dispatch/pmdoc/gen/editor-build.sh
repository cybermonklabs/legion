#!/usr/bin/env bash
set -euo pipefail

pmdoc=$1/packages/envoy/internal/dispatch/pmdoc output=$2
mkdir -p "$output/gen" "$output/schema" "$output/testdata"
bundle() {
  (cd "$pmdoc/gen" && NODE_ENV=production bun build "$1" --target=bun --outfile "$output/gen/$2" >&2)
}
bundle differential.ts editor.js
bundle headless-writer.ts headless-writer.js
bundle page-writer.ts page-writer.js
writer=page-writer.js
if [ -f "$1/packages/proof-editor/src/markdown-writer.ts" ]; then writer=headless-writer.js; fi
cp "$output/gen/$writer" "$output/gen/writer.js"
cp "$pmdoc/schema/blocks.json" "$output/schema/"
cp -R "$pmdoc/testdata/corpus" "$pmdoc/testdata/diffcorpus" "$output/testdata/"
