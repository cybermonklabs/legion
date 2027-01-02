set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail $(grep -oE '\[[0-9.]+m?s\]$' /work/tmp/o | tail -1)"; [ $s = 0 ] || { grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12; [ $w != head ] || grep -E '^(Expected|Received)|^[-+] ' /work/tmp/o | cut -c1-600 | head -40 | sed 's/^/CTL   /'; }); }
for p in envoy-client pi-shared claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"
grep -E '\.ts$' changed.txt | xargs bunx biome check --write --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL left exit $?"; grep -aE 'lint/|assist/' /work/tmp/o | cut -c1-200 | head; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo
git checkout -q -- packages
H=src/host/session-mail-host.test.ts M=tests/claude-native-mail.test.ts N=src/host-records-native-stops.test.ts
python3 -I ctl.py debug; (cd packages/envoy-client; bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline $H -t 'fails to answer for one message' 2>&1 | grep -E 'DBG|^[-+ ] |pass|fail' | sed 's/^/CTL dbg /'); git checkout -q -- packages
t head envoy-client $H; t head claude-envoy $M; t head claude-envoy tests/claude-record-delivery.test.ts; t head claude-envoy tests/codex-native-mail.test.ts
for f in $N src/host-records-stop-returns.test.ts src/host-records-native.test.ts; do t head pi-envoy $f; done
c() { n=$1; shift; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; while [ $# -gt 0 ]; do t $n $1 $2; shift 2; done; git checkout -q -- packages; }
c one-fails-all envoy-client $H claude-envoy $M
c placed-holds-up envoy-client $H
c waiting-holds-up envoy-client $H
