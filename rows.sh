set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
for p in envoy-client claude-envoy pi-envoy pi-legion pi-shared; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
cd packages/claude-envoy; for f in tests/mod-link.test.ts tests/mod-post-limit.test.ts tests/mod-switch.test.ts tests/claude-native-mail.test.ts; do timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $f > /work/tmp/o 2>&1; echo "CTL head $f exit $? $(grep -cE '^\(pass\)' /work/tmp/o) pass"; grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | head; done
F="tests/codex-lifecycle-end.test.ts tests/codex-phase-lock.test.ts tests/codex-role-outcomes.test.ts tests/codex-role-server.test.ts tests/codex-role-stale-plugin.test.ts"
grep '"test:main"' package.json; nproc
for i in 1 2; do s=$(date +%s%N); timeout -k 2 200 bun run test:main --timeout=60000 $F > /work/tmp/o 2>&1; echo "CTL role $i exit $? $((($(date +%s%N)-s)/1000000)) ms"; tail -4 /work/tmp/o; grep -E '^\((pass|fail)\)' /work/tmp/o | sed -E 's/.*\[([0-9.]+)ms\]$/\1/' | paste -sd+ | bc; done
echo ROWS; grep -E '^\((pass|fail)\)|^tests/' /work/tmp/o | cut -c1-200
