set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 240 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:|^[-+] |^ *\^' /work/tmp/o | cut -c1-260 | head -${LINES_OF:-14}); }
for p in pi-envoy claude-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -E '^(packages/|  . packages)?[^ ]*\.ts(:[0-9:]+)? (format|lint|assist)' /work/tmp/o | cut -c1-160
grep -E '\.ts$' changed.txt | xargs bunx biome check --write > /dev/null 2>&1; echo "LAY $(git diff | gzip -9 | base64 -w0)" | fold -w 180; echo; git checkout -q -- packages
N=src/host-records-native-stops.test.ts M=tests/claude-native-mail.test.ts D=tests/claude-record-delivery.test.ts W=tests/envoy-channel-paths.test.ts
LINES_OF=40
t head pi-envoy $N
t head pi-envoy src/host-records-stops.test.ts
for f in $M $D $W tests/native-channel.test.ts tests/claude-record-turns.test.ts; do t head claude-envoy $f; done
LINES_OF=12
c() { n=$1; shift; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; while [ $# -gt 0 ]; do t $n $1 $2; shift 2; done; git checkout -q -- packages || echo "CTL $n not undone"; }
c omp-by-id pi-envoy $N
c omp-no-set pi-envoy $N
c claude-by-id claude-envoy $M
c claude-counted claude-envoy $D
c claude-dropped claude-envoy $W
