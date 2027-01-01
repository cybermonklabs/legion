set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || { grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12; [ $w != head ] || grep -E '^(Expected|Received)|^[-+] ' /work/tmp/o | cut -c1-600 | head -30 | sed 's/^/CTL   /'; }); }
for p in envoy-client claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -E '^(packages/|  . packages)?[^ ]*\.ts(:[0-9:]+)? (format|lint|assist)' /work/tmp/o | cut -c1-160
grep -E '\.ts$' changed.txt | xargs bunx biome check --write > /dev/null 2>&1; echo "LAY $(git diff | gzip -9 | base64 -w0)" | fold -w 180; echo; git checkout -q -- packages
M=tests/claude-native-mail.test.ts H=src/claude-host-records.test.ts R=src/host/records-native.test.ts X=src/host/session-transport.test.ts
for f in $R $X src/host/session-mail-host.test.ts; do t head envoy-client $f; done
for f in $M $H tests/claude-record-scope.test.ts tests/claude-record-takeover.test.ts tests/claude-cleared-cards.test.ts tests/claude-record-delivery.test.ts tests/native-channel.test.ts; do t head claude-envoy $f; done
c() { n=$1; shift; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; while [ $# -gt 0 ]; do t $n $1 $2; shift 2; done; git checkout -q -- packages || echo "CTL $n not undone"; }
c empty-only claude-envoy $M
c copies-too claude-envoy $M
c old-too claude-envoy $M
c lost-is-native envoy-client $R
c blind-copy envoy-client $X claude-envoy $M
c with-facts envoy-client $X
c one-stops-all envoy-client $X
c move-loses-facts claude-envoy $M
c names-no-origin claude-envoy $M
