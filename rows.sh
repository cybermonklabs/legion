set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy; mkdir -p /work/tmp/load
seq 1 2400 | xargs -P 32 -I{} sh -c 'timeout -k 2 240 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts -t "takes off as person, ends in both" > /work/tmp/load/{} 2>&1; echo "$?" > /work/tmp/load/{}.s'
echo "CTL load $(cat /work/tmp/load/*.s | grep -cx 0) of 2400 green"; cat /work/tmp/load/*[0-9] | grep -aE '^\(fail\)|^error' | sed 's/ \[.*//' | sort | uniq -c | sort -rn | head -12 | sed 's/^/CTL load /'
for f in $(grep -l '^(fail)' /work/tmp/load/*[0-9] | head -4); do echo "CTL == $f"; cut -c1-400 $f | head -90 | sed 's/^/CTL   /'; done
