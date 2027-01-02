set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy; bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts -t 'dbg ' 2>&1 | grep -E 'DBG|^error|^\((pass|fail)\) dbg' | sed 's/^/CTL /' | cut -c1-420
