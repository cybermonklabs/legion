set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12); }
for p in envoy-client; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
bunx biome check --diagnostic-level=warn --max-diagnostics=none $(grep -E '\.ts$' changed.txt) > /work/tmp/o 2>&1; echo "CTL biome exit $?"; tail -30 /work/tmp/o | cut -c1-200
R=src/host/native-removals.test.ts
t head envoy-client $R
t head envoy-client src/host/removals.test.ts
t head envoy-client src/host/session-mail-host.test.ts
cp probe.test.ts packages/envoy-client/src/host/probe.test.ts; (cd packages/envoy-client; timeout -k 2 100 bun test --timeout=60000 src/host/probe.test.ts 2>&1 | grep -E '^EV|fail|error' | cut -c1-900); rm packages/envoy-client/src/host/probe.test.ts
python3 -I ctl.py other-waits && t other-waits envoy-client $R
