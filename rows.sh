set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
play() { (cd packages/claude-envoy; bun test ./tests/zz-held-proof.test.ts > /work/tmp/o 2>&1; echo "CTL $1 proof exit $?"; grep -aE "PROOF|\(pass\)|\(fail\)|error:|Expected|Received| pass| fail" /work/tmp/o | cut -c1-400 | head -30); }
play head
git apply fix.diff && echo "CTL fix applied"
play with-the-repair
(cd packages/claude-envoy; bun test ./tests/native-channel.test.ts > /work/tmp/o 2>&1; echo "CTL with-the-repair native-channel exit $?"; grep -aE "\(fail\)| pass| fail" /work/tmp/o | head)
(cd packages/envoy-client; bun test ./src/host/session-mail-host.test.ts > /work/tmp/o 2>&1; echo "CTL with-the-repair session-mail-host exit $?"; grep -aE "\(fail\)| pass| fail" /work/tmp/o | head -20)
exit 0
