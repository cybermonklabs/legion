set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 f=$2; shift 2; (cd packages/claude-envoy; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$f" "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $f exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || { grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12; [ $w != head ] || grep -E '^[-+] ' /work/tmp/o | cut -c1-300 | head -30 | sed 's/^/CTL   /'; }); }
M=tests/mod-post-limit.test.ts D=tests/claude-record-delivery.test.ts N=tests/claude-native-mail.test.ts
(cd packages/claude-envoy; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types exit $?"; grep 'error TS' /work/tmp/o | cut -c1-300 | head -4)
bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/claude-envoy/tests/card-keeper.test.ts packages/claude-envoy/$M packages/claude-envoy/$D packages/claude-envoy/$N > /work/tmp/o 2>&1; echo "CTL biome exit $?"
for f in tests/card-keeper.test.ts $M $D $N tests/native-channel.test.ts tests/claude-record-turns.test.ts tests/claude-busy-note.test.ts; do t head $f; done
c() { n=$1; shift; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; t $n "$@"; git checkout -q -- packages; }
c over-once $M
c path-closes $D
c own-alone $D
c old-lists $N -t "is not named by a Stop once its Retry"
c old-lists $D -t "names no message where the native path"
for f in tests/mod-writer.test.ts tests/mod-session.test.ts tests/mod-switch.test.ts tests/mod.test.ts tests/claude-cleared-cards.test.ts tests/claude-stop-told.test.ts $(cd packages/claude-envoy; ls tests/mod-writer-*.test.ts); do t head $f; done
c row-limit tests/card-keeper.test.ts; c written-twice tests/card-keeper.test.ts; c ninth tests/card-keeper.test.ts; c other-name $D
