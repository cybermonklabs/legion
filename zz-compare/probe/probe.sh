#!/usr/bin/env bash
# Scratch probe for a build Job: the editor's documents and the textarea's text for Enter on an empty
# item in a sublist, then the server's Go writer over those documents, then the report.
set -euo pipefail
root=$1; out=$2; here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$out"
cd "$root/packages/proof-editor"
bun "$here/nested-empty.ts" collect "$root" "$out"
cd "$root/packages/envoy/internal/dispatch/pmdoc"
PMDOC_RENDER_BLOCKS_IN="$out/nested-docs.json" PMDOC_RENDER_BLOCKS_OUT="$out/nested-rendered.json" go test -count=1 -run '^TestRenderBlocks$' .
cd "$root/packages/proof-editor"
bun "$here/nested-empty.ts" report "$root" "$out"
