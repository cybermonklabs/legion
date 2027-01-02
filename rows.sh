set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || { grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12; [ $w != head ] || grep -E '^(Expected|Received)|^[-+] ' /work/tmp/o | cut -c1-600 | head -40 | sed 's/^/CTL   /'; }); }
for p in envoy-client pi-shared claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"
grep -E '\.ts$' changed.txt | xargs bunx biome check --write --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL left exit $?"; grep -aE 'lint/|assist/' /work/tmp/o | cut -c1-200 | head; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo
git checkout -q -- packages
t head envoy-client src/host/session-transport.test.ts
t head envoy-client src/host/session-mail-host.test.ts
t head envoy-client src/host/records-native.test.ts
t head envoy-client src/host/transport-path.test.ts
t head claude-envoy tests/claude-native-roles.test.ts
t head claude-envoy tests/claude-native-mail.test.ts
t head pi-envoy src/host-records-native.test.ts
t head claude-envoy tests/codex-native-new-thread.test.ts
c() { n=$1 p=$2 f=$3; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; t $n $p $f; git checkout -q -- packages; }
c no-look envoy-client src/host/session-transport.test.ts
c no-look claude-envoy tests/claude-native-roles.test.ts
c no-look pi-envoy src/host-records-native.test.ts
c no-start claude-envoy tests/claude-native-roles.test.ts
c alone envoy-client src/host/session-transport.test.ts
c unread envoy-client src/host/session-mail-host.test.ts
