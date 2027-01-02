set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy; mkdir -p /work/tmp/load
python3 -I ../../dbg.py || exit 1
seq 1 400 | xargs -P 32 -I{} sh -c 'timeout -k 2 240 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline tests/claude-native-mail.test.ts -t "asked for again, and that Envoy then takes off" > /work/tmp/load/{} 2>&1; echo "$?" > /work/tmp/load/{}.s'
echo "CTL load $(cat /work/tmp/load/*.s | grep -cx 0) of 400 green"; cat /work/tmp/load/*[0-9] | grep -aE '^\(fail\)|^error' | sed 's/ \[.*//' | sort | uniq -c | sort -rn | head -12 | sed 's/^/CTL load /'
cat /work/tmp/load/*[0-9] | grep -a '^DBG' | cut -c1-900 | head -8 | sed 's/^/CTL /'
grep -l '^(fail)' /work/tmp/load/*[0-9] | head -1 | xargs -r cat | head -90 | cut -c1-240 | sed 's/^/CTL   /'
