set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
python3 -I dbg.py; cd packages/envoy-client; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline src/host/session-transport.test.ts -t "a saved card" > /work/tmp/o 2>&1; echo "CTL dbg exit $?"; grep -aE "DBG|^error|^.fail|^.pass" /work/tmp/o | cut -c1-900 | sed "s/^/CTL   /"
