set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 f=$2; shift 2; (cd packages/claude-envoy; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $f "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $f exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:|^ *[-+>] |Expected|Received|^ +at ' /work/tmp/o | cut -c1-300 | head -60); }
(cd packages/claude-envoy; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -12)
L=tests/mod-link.test.ts O=tests/mod-post-limit.test.ts S=tests/mod-session.test.ts A=tests/agent-stream-control.test.ts
for f in $L $O $S $A tests/mod-switch.test.ts tests/agent-stream-claude.test.ts tests/envoy-channel-consumer.test.ts tests/mod-holder.test.ts tests/recorded-user-turns.test.ts; do [ -e packages/claude-envoy/$f ] && t head $f; done
c() { python3 -I ctl.py $1 && t $1 $2 | grep -E '^CTL|^\(fail\)|^error'; git checkout -q -- packages; }
c no-stay $O; c late-poll $O; c no-other $S; c no-await $A; c ask-once $L
bunx biome check --write $(grep -E '\.tsx?$' changed.txt) > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -E '^(packages|[a-z/.-]+\.ts)' /work/tmp/o | head; echo "LAY $(git diff | gzip -9 | base64 -w0)"
