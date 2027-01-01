set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:|^ *[-+>] |Expected|Received|^ +at ' /work/tmp/o | cut -c1-400 | head -60); }
for p in envoy-client; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
bunx biome check --diagnostic-level=warn --max-diagnostics=none $(grep -E 'envoy-client/.*\.ts$' changed.txt) > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -E '\.ts(:[0-9:]+)? (format|lint|assist)' /work/tmp/o | cut -c1-160
grep -E 'envoy-client/.*\.ts$' changed.txt | xargs bunx biome check --write > /dev/null 2>&1; echo "LAY $(git diff | gzip -9 | base64 -w0)" | fold -w 180; echo; git checkout -q -- packages
T=src/host/session-transport.test.ts
t head claude-envoy tests/claude-native-mail.test.ts -t 'session handled shows on the relay|record file is gone'
t head envoy-client $T
for c in no-relay no-waiting no-mark once-only; do python3 -I ctl.py $c && t $c envoy-client $T -t 'saved card that another session handled' | grep -E '^CTL|^\(fail\)'; git checkout -q -- packages; done
