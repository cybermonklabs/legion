set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 250 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:|^Expected|^Received' /work/tmp/o | cut -c1-300 | head -20); }
for p in envoy-client claude-envoy pi-envoy pi-shared; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"; sed 's/^/CTL b /' /work/tmp/o | cut -c1-170 | head -60
grep -E '\.ts$' changed.txt | xargs bunx biome check --write > /dev/null 2>&1; echo "LAY $(git diff | gzip -9 | base64 -w0)" | fold -w 180; echo; git checkout -q -- packages
N='that Dispatch does not take'
t head envoy-client src/host/session-mail-host.test.ts
t head claude-envoy tests/claude-native-mail.test.ts -t "$N"
t head claude-envoy tests/codex-native-mail.test.ts -t "$N"
t head pi-envoy src/host-records-native.test.ts
for c in ca cb; do cp -r ctl/$c/. .; t $c claude-envoy tests/claude-native-mail.test.ts -t "$N"; t $c claude-envoy tests/codex-native-mail.test.ts -t "$N"; t $c pi-envoy src/host-records-native.test.ts -t "$N"; git checkout -q -- packages; done
