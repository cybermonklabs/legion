set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || { grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -40; [ $w != head ] || grep -E '^(Expected|Received)|^[-+] ' /work/tmp/o | cut -c1-600 | head -24 | sed 's/^/CTL   /'; }); }
(cd packages/claude-envoy; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types claude-envoy exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -12)
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -aE 'lint/|assist/' /work/tmp/o | cut -c1-200 | head
grep -E '\.ts$' changed.txt | xargs bunx biome check --write > /dev/null 2>&1; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo; git checkout -q -- packages
for f in tests/card-keeper.test.ts tests/mod.test.ts tests/mod-post-limit.test.ts tests/mod-writer.test.ts; do t head claude-envoy $f; done
c() { n=$1 f=$2; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; t $n claude-envoy $f; git checkout -q -- packages; }
k() { (cd packages/claude-envoy; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types of $1 exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -12); bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/claude-envoy/tests/mod-switch.test.ts > /work/tmp/o 2>&1; echo "CTL biome of $1 exit $?"; grep -aE 'lint/|assist/|format|━|×' /work/tmp/o | cut -c1-240 | head -12 | sed 's/^/CTL biome says /'; }
bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/claude-envoy/tests/mod-switch.test.ts > /work/tmp/o 2>&1; echo "CTL biome of the unchanged mod-switch exit $?"
python3 -I ctl.py switch-row && { k switch-row; cp packages/claude-envoy/tests/mod-switch.test.ts /work/tmp/sw; bunx biome check --write packages/claude-envoy/tests/mod-switch.test.ts > /dev/null 2>&1; diff /work/tmp/sw packages/claude-envoy/tests/mod-switch.test.ts | head -30 | sed 's/^/CTL layout /'; t head claude-envoy tests/mod-switch.test.ts; git checkout -q -- packages; }
c never-keep tests/card-keeper.test.ts
c at-subagent tests/card-keeper.test.ts
c before-result tests/card-keeper.test.ts
c at-abort tests/card-keeper.test.ts
c not-asked tests/card-keeper.test.ts
c no-quiet tests/card-keeper.test.ts
c cut-call tests/card-keeper.test.ts
c stop-unseen tests/card-keeper.test.ts
c stop-stays tests/card-keeper.test.ts
c no-bound tests/card-keeper.test.ts
c held-twice tests/card-keeper.test.ts
c at-step tests/card-keeper.test.ts
c held-id tests/card-keeper.test.ts
for f in mod-session mod-link mod-record-attribution mod-writer-orders mod-writer-server-orders claude-busy-note agent-stream-control claude-cleared-cards claude-native-mail claude-left-command claude-record-session claude-stop-told native-channel claude-stop mod-orders mod-orders-2 mod-orders-7 mod-orders-12; do t head claude-envoy tests/$f.test.ts; done
