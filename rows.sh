set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
play() { (cd packages/claude-envoy; bun test ./tests/claude-native-mail.test.ts -t "PROOF|a Stop gives a message sent as" > /work/tmp/o 2>&1; echo "CTL $1 exit $?"; grep -aE "PROOF|\(pass\)|\(fail\)|error:|Expected|Received|^\+|^-" /work/tmp/o | cut -c1-700 | head -60); }
play head
cp old-stop-told.ts packages/pi-shared/src/stop-told.ts
play old-rule
exit 0
