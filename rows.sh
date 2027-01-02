set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy; for f in zz-held-proof native-channel; do bun test ./tests/$f.test.ts > /work/tmp/o 2>&1; echo "CTL $f exit $?"; grep -aE "PROOF|\(fail\)|error:|Expected|Received| pass| fail" /work/tmp/o | cut -c1-400 | head -30; done
bunx tsc --noEmit -p . > /work/tmp/t 2>&1; echo "CTL types claude-envoy exit $?"; head -5 /work/tmp/t
exit 0
