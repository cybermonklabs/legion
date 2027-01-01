set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy
t() { w=$1; shift; timeout -k 2 150 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -aE '^(EV|ANSWER|ATTR|TRACE|\(fail\)|error)|Expected|Received' /work/tmp/o | tail -40 | cut -c1-400; }
bun run typecheck > /work/tmp/o 2>&1; echo "CTL types claude-envoy exit $?"; grep 'error TS' /work/tmp/o | cut -c1-300
t head tests/claude-native-mail.test.ts -t 'still writing when the path moves'
t head tests/claude-native-roles.test.ts
cp src/envoy-channel-server.ts /work/tmp/a; cp src/claude-record-delivery.ts /work/tmp/b; cp tests/claude-cleared-cards.test.ts /work/tmp/c
cp trace-server.txt src/envoy-channel-server.ts; cp trace-delivery.txt src/claude-record-delivery.ts; cp trace-cards.txt tests/claude-cleared-cards.test.ts
t trace tests/claude-cleared-cards.test.ts -t 'takes the saved cards along'; grep -a TRACE /work/tmp/o | cut -c1-400
cp /work/tmp/a src/envoy-channel-server.ts; cp /work/tmp/b src/claude-record-delivery.ts; cp /work/tmp/c tests/claude-cleared-cards.test.ts
for f in claude-native-mail native-channel codex-native-moves claude-native-stops mod-session; do [ -f tests/$f.test.ts ] && t head tests/$f.test.ts; done
ls tests | grep -iE 'mod-' | tr '\n' ' '
