set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy; M=tests/claude-native-mail.test.ts; mkdir -p /work/tmp/fl
one() { timeout -k 2 400 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $M > /work/tmp/fl/$1 2>&1; echo "CTL file $1 exit $?"; }
for r in 1 2 3 4; do for i in 1 2 3 4 5 6 7 8; do one $r-$i & done; wait; done
grep -ahE '^\(fail\)' /work/tmp/fl/* | sed 's/ \[.*//' | sort | uniq -c | sed 's/^/CTL red /'
f=$(grep -alE '^\(fail\)' /work/tmp/fl/* | head -1); [ -z "$f" ] || { n=$(grep -anE '^\(fail\)' $f | head -1 | cut -d: -f1); sed -n "$((n>60?n-60:1)),${n}p" $f | cut -c1-240 | sed 's/^/CTL | /'; }
