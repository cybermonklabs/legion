set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy
for f in tests/mod-writer-orders.test.ts tests/mod-writer-server-orders.test.ts; do bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $f > /work/tmp/o 2>&1; echo "CTL rows claude-envoy $f exit $?"; grep -E '^\(pass\)' /work/tmp/o | sed -E 's/^\(pass\) (.*) \[([0-9.]+)ms\]$/\2 \1/' | sort -rn | head -45 | cut -c1-150 | sed 's/^/CTL R /'; done
