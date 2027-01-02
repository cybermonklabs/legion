set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy; r=(0 0)
for i in $(seq 1 24); do
  timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts > /work/tmp/o 2>&1; s=$?
  echo "CTL run $i exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"
  [ $s = 0 ] || { grep -nE -A14 'Unhandled|[A-Za-z]*Error:|^error|^\(fail\)|panic' /work/tmp/o | cut -c1-260 | sed -n 1,60p | sed 's/^/CTL   /'; tail -12 /work/tmp/o | cut -c1-260 | sed 's/^/CTL tail /'; }
done
