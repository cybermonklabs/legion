set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail $(grep -oE '\[[0-9.]+m?s\]$' /work/tmp/o | tail -1)"; [ $s = 0 ] || { grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12; [ $w != head ] || grep -E '^(Expected|Received)|^[-+] ' /work/tmp/o | cut -c1-600 | head -40 | sed 's/^/CTL   /'; }); }
for p in envoy-client pi-shared claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"
grep -E '\.ts$' changed.txt | xargs bunx biome check --write --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL left exit $?"; grep -aE 'lint/|assist/' /work/tmp/o | cut -c1-200 | head; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo
git checkout -q -- packages
N=src/host-records-native-stops.test.ts
for f in $(git grep -l 'startTurn(' -- packages/pi-envoy/src | sed 's#^packages/pi-envoy/##'); do t head pi-envoy $f; done
c() { python3 -I ctl.py $1 || { echo "CTL $1 not made"; return; }; t $1 pi-envoy $2; git checkout -q -- packages; }
c slow $N
c slow-once $N
c slow-once-waits $N
cd packages/pi-envoy; mkdir -p /work/tmp/load; export N
seq 1 200 | xargs -P 24 -I{} sh -c 'timeout -k 2 240 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline "$N" > /work/tmp/load/{} 2>&1; echo "$?" > /work/tmp/load/{}.s'
echo "CTL load $(cat /work/tmp/load/*.s | grep -cx 0) of 200 green"; cat /work/tmp/load/*[0-9] | grep -aE '^\(fail\)|^error' | sed 's/ \[.*//' | sort | uniq -c | sort -rn | head -12 | sed 's/^/CTL load /'
