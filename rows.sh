set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/card-keeper.test.ts -t "never answers" 2>&1 | grep -E "DBG|^\((pass|fail)|error|^Received|^Expected|^  *\"" | cut -c1-900 | sed 's/^/CTL /'
