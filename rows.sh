set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || { grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12; [ $w != head ] || grep -E '^(Expected|Received)|^[-+] ' /work/tmp/o | cut -c1-600 | head -40 | sed 's/^/CTL   /'; }); }
for p in envoy-client pi-shared claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"
grep -E '\.ts$' changed.txt | xargs bunx biome check --write --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL left exit $?"; grep -aE 'lint/|assist/' /work/tmp/o | cut -c1-200 | head; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo
git checkout -q -- packages
W=tests/mod-writer.test.ts S=tests/mod-session.test.ts
for f in tests/card-keeper.test.ts tests/mod-post-limit.test.ts tests/claude-cleared-cards.test.ts tests/claude-busy-note.test.ts $W $S tests/mod.test.ts tests/mod-switch.test.ts tests/mod-link.test.ts tests/claude-native-mail.test.ts tests/claude-stop-told.test.ts src/claude-host-records.test.ts; do t head claude-envoy $f; done
c() { n=$1 f=$2; python3 -I ctl.py $n || { echo "CTL $n not made"; return; }; t $n claude-envoy $f; git checkout -q -- packages; }
for n in row-no-limit note-no-limit held-no-limit no-letgo; do c $n $W; done
for n in letgo-unheard end-by-name; do c $n $S; done
for n in no-note note-always; do c $n tests/claude-native-mail.test.ts; done
k() { n=$1 f=$2; python3 -I ctl2.py $n || { echo "CTL $n not made"; return; }; t $n claude-envoy $f; git checkout -q -- packages; }
for n in never-keep not-asked at-abort stop-unseen no-bound no-wait storing-back late-silent refused-stays; do k $n tests/card-keeper.test.ts; done
