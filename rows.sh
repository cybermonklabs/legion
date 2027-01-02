set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
(cd packages/pi-envoy; bun test ./src/host-records-native.test.ts -t "PROOF|a new conversation that Envoy has not answered" > /work/tmp/o 2>&1; echo "CTL head exit $?"; grep -aE "^PROOF|\(pass\)|\(fail\)|error:|^[-+] |^ *[0-9]+ (pass|fail)" /work/tmp/o | cut -c1-500 | head -60)
exit 0
