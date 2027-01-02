set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -qE '^\(fail\)' /work/tmp/o || tail -15 /work/tmp/o | cut -c1-300 | sed 's/^/CTL tail /'; [ $s = 0 ] || grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12); }
for p in claude-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -E '^(packages/|  . packages)?[^ ]*\.ts(:[0-9:]+)? (format|lint|assist)' /work/tmp/o | cut -c1-160
grep -E '\.ts$' changed.txt | xargs bunx biome check --write > /dev/null 2>&1; echo "LAY $(git diff | gzip -9 | base64 -w0)" | fold -w 180; echo; git checkout -q -- packages
S=tests/mod-session.test.ts A=tests/agent-stream-claude.test.ts
W=tests/mod-writer.test.ts
for f in $W tests/claude-stop-told.test.ts tests/claude-record-stop.test.ts tests/claude-record-delivery.test.ts tests/mod-writer-orders.test.ts tests/mod.test.ts tests/claude-stop.test.ts $S $A tests/mod-post-limit.test.ts tests/mod-link.test.ts; do t head claude-envoy $f; done
c() { n=$1; shift; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; while [ $# -gt 0 ]; do t $n $1 $2; shift 2; done; git checkout -q -- packages || echo "CTL $n not undone"; }
c names-qa claude-envoy $S
c row-of-other claude-envoy $A
for n in names-saving names-requested names-taken no-words-back; do c $n claude-envoy $W; done
c earlier-counts claude-envoy tests/claude-stop-told.test.ts
