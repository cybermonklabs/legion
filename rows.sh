set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy; bun run typecheck 2>&1 | grep 'error TS' | cut -c1-400 | head
for i in 1 2 3; do timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/codex-native-mail.test.ts > /work/tmp/o 2>&1; echo "CTL head $i exit $? $(grep -cE '^\(pass\)' /work/tmp/o) pass"; grep -E '^\(fail\)|^error:|Expected|Received|^[+-] ' /work/tmp/o | cut -c1-300 | head -20; done
(cd ../..; python3 -I ctl.py no-relay); git diff --stat | tail -1
timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/codex-native-mail.test.ts -t 'after a restart on the relay' > /work/tmp/o 2>&1; echo "CTL no-relay exit $?"; grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | head -5
