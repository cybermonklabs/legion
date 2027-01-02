#!/usr/bin/env bash
set -euo pipefail

bun=$1 pmdoc=$2 output=$3
mkdir -p "$output/gen" "$output/schema"
(cd "$pmdoc/gen" && "$bun" build differential.ts --target=bun --outfile "$output/gen/editor.js" >&2)
cp "$pmdoc/schema/blocks.json" "$output/schema/"
