set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
(cd packages/claude-envoy; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types claude-envoy exit $?"; grep 'error TS' /work/tmp/o | cut -c1-300 | head -6)
python3 -I ctl.py || echo "CTL dbg not made"
cd packages/claude-envoy; timeout -k 2 100 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts -t 'keeps back and that another' > /work/tmp/o 2>&1; echo "CTL dbg exit $?"; grep -vE '^\((skip|pass)' /work/tmp/o | cut -c1-1500 | head -140 | sed 's/^/CTL D /'
