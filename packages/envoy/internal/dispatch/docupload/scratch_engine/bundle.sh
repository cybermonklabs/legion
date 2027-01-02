#!/bin/bash
# Builds the editor's code of this tree for the Go tests.
cd "$(git rev-parse --show-toplevel)" || exit 1
here=$PWD/packages/envoy/internal/dispatch/docupload/scratch_engine bundle=$PWD/packages/envoy/internal/dispatch/editorengine/bundle
sum=$(sha256sum bun.lock | cut -d' ' -f1)
if [ "$(cat node_modules/.scratch-sum 2>/dev/null)" != "$sum" ]; then
  /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -2
  echo "$sum" > node_modules/.scratch-sum
fi
cd packages/proof-editor && bun scripts/build-engine-bundle.ts --out "$here/engine.js" && cp "$here/engine.js" "$bundle/engine.js" && bun scripts/engine-answers.ts --engine "$here/engine.js" --out "$bundle/start.json"
