set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 250 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:|^ *[-+>] |Expected|Received|^ +at ' /work/tmp/o | cut -c1-400 | head -60); }
for p in envoy-client claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
M=src/host/session-mail-host.test.ts
t head envoy-client $M
t head envoy-client src/host/session-transport.test.ts
t head pi-envoy extensions/envoy.test.ts -t 'registers the shared eight-tool contract'
t head pi-envoy src/host-records-native.test.ts
t head claude-envoy tests/claude-record-turns.test.ts
t head claude-envoy tests/saved-answer.test.ts
for c in no-line role-too; do python3 -I ctl.py $c && t $c envoy-client $M | grep -E '^CTL|^\(fail\)|^error'; git checkout -q -- packages; done
bunx biome check --write $(grep -E '\.tsx?$' changed.txt) > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -E '^packages.* (lint|format|assist)' /work/tmp/o | head; echo "LAY $(git diff | gzip -9 | base64 -w0)"
