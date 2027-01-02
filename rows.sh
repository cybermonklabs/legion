set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12); }
for p in envoy-client claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -E '^(packages/|  . packages)?[^ ]*\.ts(:[0-9:]+)? (format|lint|assist)' /work/tmp/o | cut -c1-160
grep -E '\.ts$' changed.txt | xargs bunx biome check --write > /dev/null 2>&1; echo "LAY $(git diff | gzip -9 | base64 -w0)" | fold -w 180; echo; git checkout -q -- packages
H="src/host/session-mail-host.test.ts" T="src/host/session-transport.test.ts" P=src/host-records-native.test.ts
M=tests/claude-native-mail.test.ts O=tests/codex-native-mail.test.ts
t head envoy-client $H
t head envoy-client $T
for f in $M $O tests/claude-record-takeover.test.ts tests/codex-native-paths.test.ts tests/codex-native-new-thread.test.ts tests/claude-cleared-cards.test.ts tests/codex-host-records.test.ts tests/codex-pod-session.test.ts tests/claude-record-session.test.ts; do [ -f packages/claude-envoy/$f ] && t head claude-envoy $f; done
t head pi-envoy $P
c() { n=$1; shift; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; while [ $# -gt 0 ]; do t $n $1 $2; shift 2; done; git checkout -q -- packages || echo "CTL $n not undone"; }
c no-word envoy-client $H envoy-client $T
c any-record envoy-client $H
c no-wait envoy-client $H
c handled-too envoy-client $H
c no-list-gap envoy-client $H
c relay-too envoy-client $T
c no-file claude-envoy $O claude-envoy $M
c no-omp pi-envoy $P
