set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 300 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || { grep -E '^\(fail\)' /work/tmp/o | sed 's/ \[[0-9.]*m*s\]$//' | sort -u | cut -c1-260; [ "$w" != head ] || grep -B2 -A22 '^error:' /work/tmp/o | cut -c1-200 | head -60 | sed 's/^/CTL | /'; }); }
for p in envoy-client pi-shared claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -aE 'lint/|assist/' /work/tmp/o | cut -c1-200 | head
grep -E '\.ts$' changed.txt | xargs bunx biome check --write --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL left exit $?"; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo
git checkout -q -- packages
H=src/host/session-mail-host.test.ts N=tests/codex-native-mail.test.ts
for f in $H src/host/session-transport.test.ts src/host/records-native.test.ts; do t head envoy-client $f; done
for f in $N tests/codex-native-paths.test.ts tests/codex-native-new-thread.test.ts tests/codex-native-roles.test.ts tests/claude-native-mail.test.ts; do [ -f packages/claude-envoy/$f ] && t head claude-envoy $f; done
t head pi-envoy src/host-records-native.test.ts
c() { n=$1; shift; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; while [ $# -gt 0 ]; do t $n $1 $2 -t 'list (was|is) lost'; shift 2; done; git checkout -q -- packages; }
for n in no-false any-false loss-hidden; do c $n envoy-client $H claude-envoy $N; done
for n in no-pod any-source; do c $n claude-envoy $N; done
