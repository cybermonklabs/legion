set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || { grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12; [ $w != head ] || grep -E -A4 '^error:' /work/tmp/o | grep -E '^error:|^ +at ' | sed 's/^/CTL at /' | cut -c1-260 | head -24; [ $w != head ] || grep -E '^(Expected|Received)|^[-+] ' /work/tmp/o | cut -c1-600 | head -30 | sed 's/^/CTL   /'; }); }
for p in envoy-client claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -E '^(packages/|  . packages)?[^ ]*\.ts(:[0-9:]+)? (format|lint|assist)' /work/tmp/o | cut -c1-160
grep -E '\.ts$' changed.txt | xargs bunx biome check --write > /dev/null 2>&1; echo "LAY $(git diff | gzip -9 | base64 -w0)" | fold -w 180; echo; git checkout -q -- packages
T=src/host/session-transport.test.ts R=tests/claude-native-roles.test.ts D=tests/claude-cleared-cards.test.ts H=tests/open-asks-hook.test.ts
t head envoy-client $T
for f in $R $D $H tests/envoy-role-claim.test.ts tests/native-channel.test.ts tests/claude-native-mail.test.ts; do t head claude-envoy $f; done
t head pi-envoy src/host-records-native.test.ts
c() { n=$1; shift; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; while [ $# -gt 0 ]; do t $n $1 $2; shift 2; done; git checkout -q -- packages || echo "CTL $n not undone"; }
c note-decides claude-envoy $R claude-envoy $D
c names-after-resume claude-envoy $R
c keeps-notes claude-envoy $H
c start-needs-note claude-envoy $R
c names-need-note envoy-client $T claude-envoy $R
c named-in-part envoy-client $T
c reads-once envoy-client $T
