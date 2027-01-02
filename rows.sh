set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/envoy-client; bun test ./src/host/session-transport.test.ts -t "PROOF|a saved card that another session handled" > /work/tmp/o 2>&1; echo "CTL head exit $?"; grep -aE "PROOF|\(pass\)|\(fail\)|error:|Expected|Received| pass| fail|Error" /work/tmp/o | cut -c1-900 | head -70
exit 0
