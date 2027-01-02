set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy
play() { bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $2 > /work/tmp/o 2>&1; echo "CTL $1 exit $?"; grep -aE "^PROOF|\(fail\)|\(pass\) .*PROOF|^error:|^ *[0-9]+ (pass|fail)" /work/tmp/o | cut -c1-500 | head -40; }
play keeper-proof "tests/card-keeper.test.ts -t PROOF"
play recipient-proof "tests/claude-record-delivery.test.ts -t PROOF"
play keeper-whole "tests/card-keeper.test.ts"
exit 0
