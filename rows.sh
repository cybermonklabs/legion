set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
for p in envoy-client pi-shared claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"); done
xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none < changed.txt > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -aE 'lint/|format ━' /work/tmp/o | cut -c1-200
(cd packages/claude-envoy; bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline src/claude-record-rows.test.ts > /work/tmp/o 2>&1; echo "CTL head record-rows exit $?")
