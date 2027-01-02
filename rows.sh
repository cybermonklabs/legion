set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
for p in envoy-client pi-shared claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -8); done
xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none < changed.txt > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -aE 'lint/|assist/| format' /work/tmp/o | cut -c1-200 | head
xargs bunx biome check --write < changed.txt > /dev/null 2>&1; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo; git checkout -q -- packages
t() { d=$1; shift; (cd packages/$d; timeout -k 2 250 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; echo "CTL head $d $1 exit $? $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; grep -E '^\(fail\)' /work/tmp/o | cut -c1-300 | sort -u | head -12); }
t claude-envoy src/claude-record-rows.test.ts
t claude-envoy tests/claude-conversation.test.ts
t claude-envoy tests/claude-native-mail.test.ts
t claude-envoy tests/claude-record-delivery.test.ts
t claude-envoy tests/mod-session.test.ts
t envoy-client src/host/session-mail-host.test.ts
t envoy-client src/host/session-transport.test.ts
t pi-envoy extensions/admission-socket.test.ts
t pi-envoy src/host-records-native.test.ts
