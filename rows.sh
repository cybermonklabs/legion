set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { d=$1; shift; (cd packages/$d; timeout -k 2 150 bun test --timeout=30000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || tail -60 /work/tmp/o | cut -c1-500); }
for p in envoy-client claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400); done
t envoy-client src/host/session-transport.test.ts
t claude-envoy tests/native-channel.test.ts
t claude-envoy tests/claude-cleared-cards.test.ts
t claude-envoy tests/claude-native-roles.test.ts
t pi-envoy src/host-records-native.test.ts
t claude-envoy tests/claude-native-mail.test.ts -t 'still writing when the path moves'
grep -aE '^(EV|ANSWER|ATTR)' /work/tmp/o | tail -40
