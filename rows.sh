set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy; mkdir -p /work/tmp/load; python3 -I ../../dbg.py || exit 1
seq 1 1600 | xargs -P 32 -I{} sh -c 'timeout -k 2 240 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts -t "takes off as person, ends in both" > /work/tmp/load/{} 2>&1; echo "$?" > /work/tmp/load/{}.s'
echo "CTL load $(cat /work/tmp/load/*.s | grep -cx 0) of 1600 green"; cat /work/tmp/load/*[0-9] | grep -aE '^\(fail\)|^error' | sed 's/ \[.*//' | sort | uniq -c | sort -rn | head -12 | sed 's/^/CTL load /'
for f in $(grep -l '^(fail)' /work/tmp/load/*[0-9] | head -4); do grep -a '^DBG\|^[-+] \|^    \[\|^     *"\|^     *[0-9a-z]' $f | cut -c1-900 | head -40 | sed 's/^/CTL   /'; done
