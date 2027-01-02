set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || { grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12; [ $w != head ] || grep -E '^(Expected|Received)|^[-+] ' /work/tmp/o | cut -c1-600 | head -30 | sed 's/^/CTL   /'; }); }
for p in envoy-client claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -E '^(packages/|  . packages)?[^ ]*\.ts(:[0-9:]+)? (format|lint|assist)' /work/tmp/o | cut -c1-160
grep -E '\.ts$' changed.txt | xargs bunx biome check --write > /dev/null 2>&1; echo "LAY $(git diff | gzip -9 | base64 -w0)" | fold -w 180; echo; git checkout -q -- packages
S=src/host/session-mail-host.test.ts X=src/host/session-transport.test.ts M=tests/claude-native-mail.test.ts K=tests/codex-native-mail.test.ts P=src/host-records-native.test.ts
for f in $S $X src/host/records-native.test.ts src/host/record-delivery.test.ts src/host/saved-follows.test.ts; do [ ! -f packages/envoy-client/$f ] || t head envoy-client $f; done
for f in $M $K src/claude-host-records.test.ts tests/claude-conversation.test.ts tests/claude-cleared-cards.test.ts tests/claude-record-stop.test.ts; do t head claude-envoy $f; done
for f in $P src/host-records-repeats.test.ts; do t head pi-envoy $f; done
c() { n=$1; shift; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; while [ $# -gt 0 ]; do t $n $1 $2; shift 2; done; git checkout -q -- packages || echo "CTL $n not undone"; }
c no-list-wait envoy-client $S
c stop-not-on-relay envoy-client $X
c shows-lost envoy-client $X
c lost-by-rights envoy-client $X
c relay-sender-waits envoy-client $X
c found-untold envoy-client $S envoy-client $X
c answer-unpaid envoy-client $X
for n in list-tells-twice page-tells-twice read-is-unread any-loss to-the-second; do c $n envoy-client $S; done
for n in omp-reads-nothing omp-keeps-cleared start-is-use; do c $n pi-envoy $P; done
c claude-reads-nothing claude-envoy tests/claude-conversation.test.ts claude-envoy $M
