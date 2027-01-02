set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
(cd packages/claude-envoy; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types claude-envoy exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6)
F="packages/claude-envoy/tests/mod-writer-starts.ts packages/claude-envoy/tests/mod-writer-orders.test.ts packages/claude-envoy/tests/mod-writer-orders-2.test.ts"
bunx biome check --diagnostic-level=warn --max-diagnostics=none $F > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -aE 'lint/|assist/' /work/tmp/o | cut -c1-200 | head
bunx biome check --write $F > /dev/null 2>&1; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo
cd packages/claude-envoy; for f in mod-writer-orders mod-writer-orders-2 mod-writer-server-orders; do timeout -k 2 100 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/$f.test.ts > /work/tmp/o 2>&1; echo "CTL head claude-envoy $f exit $? $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; done
