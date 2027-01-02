set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail $(grep -oE '\[[0-9.]+m?s\]$' /work/tmp/o | tail -1)"; [ $s = 0 ] || { grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12; [ $w != head ] || grep -E '^(Expected|Received)|^[-+] ' /work/tmp/o | cut -c1-600 | head -40 | sed 's/^/CTL   /'; }); }
for p in envoy-client pi-shared claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"
grep -E '\.ts$' changed.txt | xargs bunx biome check --write --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL left exit $?"; grep -aE 'lint/|assist/' /work/tmp/o | cut -c1-200 | head; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo
git checkout -q -- packages
M=tests/claude-native-mail.test.ts D=tests/claude-record-delivery.test.ts L=tests/mod-post-limit.test.ts S=tests/mod-session.test.ts N=src/host-records-native-stops.test.ts
for f in $M $D $L $S tests/claude-record-turns.test.ts tests/claude-busy-note.test.ts tests/claude-stop-told.test.ts tests/mod-switch.test.ts; do t head claude-envoy $f; done
for f in $N src/host-records-stops.test.ts src/host-records-stop-returns.test.ts src/host-records-native.test.ts; do t head pi-envoy $f; done
t head pi-shared src/stop-told.test.ts
c() { n=$1; shift; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; while [ $# -gt 0 ]; do t $n $1 $2; shift 2; done; git checkout -q -- packages; }
c no-unsure claude-envoy $M claude-envoy $D pi-envoy $N
c first-alone pi-envoy $N
c relay-alone claude-envoy $D
c no-wait claude-envoy $L
c again-late claude-envoy $S
