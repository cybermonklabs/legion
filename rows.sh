set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:|^ *[-+>] |Expected|Received|^ +at ' /work/tmp/o | cut -c1-400 | head -60); }
for p in claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
M=tests/claude-native-mail.test.ts
t head claude-envoy $M
t head pi-envoy extensions/envoy.test.ts -t 'host leaves while Dispatch stores its 1'
for c in no-relay no-mark no-sign two-shows; do python3 -I ctl.py $c && t $c claude-envoy $M | grep -E '^CTL|^\(fail\)|^error'; git checkout -q -- packages; done
