set -uo pipefail
mkdir -p /work/rows
/work/bin/rt-npm-cache bun install --frozen-lockfile >/work/rows/install.log 2>&1
F="packages/proof-editor/src/mark-edge-spaces.ts packages/proof-editor/src/hard-break-before-html.ts packages/proof-editor/src/proof-mark-writer.ts packages/proof-editor/tests/mark-edge-spaces.test.ts"
bunx biome check --write --diagnostic-level=warn --max-diagnostics=none $F
echo "BEGINDIFF $(git diff | base64 -w0)"
bun run --cwd packages/proof-editor typecheck > /work/rows/types.log 2>&1; echo "typecheck exit $?"; tail -20 /work/rows/types.log
(cd packages/proof-editor && bun test --timeout 47000 tests/mark-edge-spaces.test.ts > /work/rows/t.log 2>&1; echo "tests exit $?"; grep -a -B45 '^(fail)' /work/rows/t.log | cut -c1-500 | grep -v '^ *[0-9]* |' | head -150; grep -aE '^ *[0-9]+ (pass|fail)' /work/rows/t.log)
