set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
python3 -I ctl.py || echo "CTL dbg not made"
cd packages/claude-envoy; timeout -k 2 100 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts -t 'its own end|sent twice' > /work/tmp/o 2>&1; echo "CTL dbg exit $?"; grep -E 'DBG|^\((pass|fail)|xpected|eceived' /work/tmp/o | cut -c1-600 | sed 's/^/CTL D /'
