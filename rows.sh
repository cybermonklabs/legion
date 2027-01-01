set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12); }
for p in envoy-client claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
bunx biome check --diagnostic-level=warn --max-diagnostics=none $(grep -E '\.ts$' changed.txt) > /work/tmp/o 2>&1; echo "CTL biome exit $?"; tail -30 /work/tmp/o | cut -c1-200
H="src/host/session-mail-host.test.ts" T="src/host/session-transport.test.ts"
t head envoy-client $H
t head envoy-client $T
for f in tests/claude-native-mail.test.ts tests/codex-native-mail.test.ts tests/codex-native-paths.test.ts; do t head claude-envoy $f; done
t head pi-envoy src/host-records-native.test.ts
for c in no-relay no-waiting no-mark; do
  python3 -I ctl.py $c || { echo "CTL $c not made"; continue; }
  t $c envoy-client $T
  [ $c = no-relay ] && t $c pi-envoy src/host-records-native.test.ts
  git checkout -q -- packages 2>/dev/null || echo "CTL $c not undone"
done
