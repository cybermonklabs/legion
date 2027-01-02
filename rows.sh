set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy
bad=0; for i in $(seq 1 40); do timeout -k 2 100 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts -t "takes off as" > /work/tmp/o 2>&1; s=$?; [ $s = 0 ] || { bad=$((bad+1)); [ $bad -gt 2 ] || grep -aE 'fail\)|^[+-] |Received|Expected' /work/tmp/o | sed 's/^/CTL D /' | cut -c1-220; }; done; echo "CTL alone 40 runs, $bad red"
bad=0; for i in $(seq 1 6); do timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts > /work/tmp/o 2>&1; s=$?; grep -a 'fail)' /work/tmp/o | sort -u | sed 's/^/CTL W /' | cut -c1-260; [ $s = 0 ] || bad=$((bad+1)); done; echo "CTL whole file 6 runs, $bad red"
