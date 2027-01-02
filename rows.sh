set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
F=packages/envoy-client/src/host/session-transport.ts
play() { (cd packages/envoy-client; bun test ./src/host/session-transport.test.ts $2 > /work/tmp/o 2>&1; echo "CTL $1 exit $?"; grep -aE "^PROOF|\(fail\)|error:|^ *[0-9]+ (pass|fail)" /work/tmp/o | cut -c1-500 | head -60); }
play head "-t PROOF"
cp asbefore-session-transport.ts $F
play without-the-new-check "-t PROOF"
cp fixed-session-transport.ts $F
play newest-id-of-the-record ""
exit 0
