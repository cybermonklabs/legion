set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
F=packages/envoy-client/src/host/session-mail-host.ts
play() { (cd packages/envoy-client; bun test ./src/host/session-mail-host.test.ts $2 > /work/tmp/o 2>&1; echo "CTL $1 exit $?"; grep -aE "^PROOF|\(fail\)|error:|waits for its own|^ *[0-9]+ (pass|fail)" /work/tmp/o | cut -c1-400 | head -40); }
play head "-t PROOF"
cp fixed-session-mail-host.ts $F
play both-lists-name-the-recipient "-t PROOF"
play both-lists-whole-file ""
exit 0
