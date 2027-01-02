set -uo pipefail
mkdir -p /work/rows
/work/bin/rt-npm-cache bun install --frozen-lockfile >/work/rows/install.log 2>&1
bunx biome check --write --diagnostic-level=warn --max-diagnostics=none packages/proof-editor/src/mark-edge-spaces.ts packages/proof-editor/src/hard-break-before-html.ts packages/proof-editor/src/proof-mark-writer.ts packages/proof-editor/tests/mark-edge-spaces.test.ts
echo BEGINDIFF; git diff | base64 -w0; echo; echo ENDDIFF
