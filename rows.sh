set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
play() { (cd packages/envoy-client; bun test ./src/host/zz-loss-proof.test.ts > /work/tmp/o 2>&1; echo "CTL $1 proof exit $?"; grep -aE "PROOF|\(pass\)|\(fail\)|error:|Expected|Received| pass| fail" /work/tmp/o | cut -c1-500 | head -40); }
play head
git apply base.diff && echo "CTL base applied"
play base
exit 0
