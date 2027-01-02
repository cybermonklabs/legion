set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy
for i in 1 2 3 4 5 6; do
  timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts > /work/tmp/o 2>&1; s=$?
  echo "CTL many $i exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"
  [ $s = 0 ] || { n=$(grep -n 'error: expect' /work/tmp/o | head -1 | cut -d: -f1); sed -n "$((n-12)),$((n+45))p" /work/tmp/o | cut -c1-420 | sed 's/^/CTL got /'; }
done
timeout -k 2 400 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/claude-native-roles.test.ts > /work/tmp/o 2>&1; s=$?
echo "CTL other tests/claude-native-roles.test.ts exit $s $(grep -cE '^.pass.' /work/tmp/o) pass $(grep -cE '^.fail.' /work/tmp/o) fail"; grep -E '^.fail.' /work/tmp/o | sort -u | head
bun run typecheck > /work/tmp/t 2>&1; echo "CTL types exit $?"; grep 'error TS' /work/tmp/t | head
