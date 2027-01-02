set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail $(grep -oE '\[[0-9.]+m?s\]$' /work/tmp/o | tail -1)"; [ $s = 0 ] || { grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12; [ $w != head ] || grep -E '^(Expected|Received)|^[-+] ' /work/tmp/o | cut -c1-600 | head -40 | sed 's/^/CTL   /'; }); }
for p in envoy-client pi-shared claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"
grep -E '\.ts$' changed.txt | xargs bunx biome check --write --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL left exit $?"; grep -aE 'lint/|assist/' /work/tmp/o | cut -c1-200 | head; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo
git checkout -q -- packages
H=src/host/session-mail-host.test.ts T=src/host/session-transport.test.ts A=extensions/admission-socket.test.ts N=src/host-records-native.test.ts M=tests/claude-native-mail.test.ts
for f in $H $T src/host/records-native.test.ts; do t head envoy-client $f; done
for f in $M tests/claude-record-delivery.test.ts tests/claude-cleared-cards.test.ts tests/codex-native-mail.test.ts; do t head claude-envoy $f; done
for f in $A $N src/card-wake.test.ts; do t head pi-envoy $f; done
c() { n=$1; shift; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; while [ $# -gt 0 ]; do t $n $1 $2; shift 2; done; git checkout -q -- packages; }
c no-word envoy-client $H
c no-list-gap envoy-client $H
c list-known envoy-client $H claude-envoy $M pi-envoy $N
c list-if-empty envoy-client $H
c told-twice envoy-client $H claude-envoy $M
c any-list envoy-client $H
c no-omp pi-envoy $N
c no-drop envoy-client $T
c two-answers envoy-client $T
c one-note envoy-client $T
c any-view pi-envoy $A
c no-file claude-envoy $M claude-envoy tests/codex-native-mail.test.ts
c swallowed envoy-client $T
c unread-view pi-envoy $A
late() { python3 -I ctl.py late-line || return; (cd packages/claude-envoy; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $M -t "takes off as person, ends in both" > /work/tmp/o 2>&1; s=$?; echo "CTL late-line $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; grep -E '^[-+] ' /work/tmp/o | cut -c1-200 | head -8 | sed 's/^/CTL   /'); git checkout -q -- packages; }
late "the repaired row"; cp oldrow.ts packages/claude-envoy/$M; late "the row as on main"
