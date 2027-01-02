set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy
for i in 1 2 3 4 5 6 7 8 9 10; do
  timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts > /work/tmp/o 2>&1; s=$?
  echo "CTL many $i exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"
  [ $s = 0 ] || { tail -8 /work/tmp/o | sed 's/^/CTL end /'; grep -n -i 'unhandled\|Error:\|error:' /work/tmp/o | head -12 | sed 's/^/CTL err /'; n=$(grep -n -i 'unhandled' /work/tmp/o | head -1 | cut -d: -f1); [ -z "$n" ] || sed -n "$((n-3)),$((n+30))p" /work/tmp/o | cut -c1-300 | sed 's/^/CTL un /'; }
done
