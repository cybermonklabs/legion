set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail $(grep -oE '\[[0-9.]+m?s\]$' /work/tmp/o | tail -1)"; [ $s = 0 ] || { grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12; [ $w != head ] || grep -E '^(Expected|Received)|^[-+] ' /work/tmp/o | cut -c1-600 | head -40 | sed 's/^/CTL   /'; }); }
for p in envoy-client pi-shared claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"
grep -E '\.ts$' changed.txt | xargs bunx biome check --write --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL left exit $?"; grep -aE 'lint/|assist/' /work/tmp/o | cut -c1-200 | head; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo
git checkout -q -- packages
H=src/host/session-mail-host.test.ts T=src/host/session-transport.test.ts N=src/host-records-native.test.ts R=tests/claude-native-roles.test.ts
for f in $H $T src/host/records-native.test.ts src/host/transport-path.test.ts; do [ ! -f packages/envoy-client/$f ] || t head envoy-client $f; done
for f in $R tests/claude-native-mail.test.ts tests/claude-cleared-cards.test.ts tests/codex-native-mail.test.ts tests/codex-native-session.test.ts; do [ ! -f packages/claude-envoy/$f ] || t head claude-envoy $f; done
for f in $N src/card-wake.test.ts src/host-records-native-stops.test.ts extensions/admission-socket.test.ts; do t head pi-envoy $f; done
c() { n=$1; shift; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; while [ $# -gt 0 ]; do t $n $1 $2; shift 2; done; git checkout -q -- packages; }
c no-first claude-envoy $R pi-envoy $N
c no-over claude-envoy $R pi-envoy $N
c never-back envoy-client $T claude-envoy $R pi-envoy $N
c any-start envoy-client $T
c old-left envoy-client $T
c later-alone envoy-client $T
c reads-at-switch envoy-client $T
c disk-alone pi-envoy $N
c newest-left envoy-client $T
c relay-unread envoy-client $T
c own-mailbox envoy-client $H
c waits-silent envoy-client $T
c at-start envoy-client $T
c unanswered-alone envoy-client $T
