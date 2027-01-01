set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
t() { w=$1 d=$2; shift 2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12); }
for p in envoy-client claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
bunx biome check --diagnostic-level=warn --max-diagnostics=none $(grep -E '\.ts$' changed.txt) > /work/tmp/o 2>&1; echo "CTL biome exit $?"; tail -30 /work/tmp/o | cut -c1-200
H="src/host/session-mail-host.test.ts"
t head envoy-client $H
t head claude-envoy tests/claude-busy-note.test.ts
t head claude-envoy tests/claude-native-mail.test.ts
t head claude-envoy tests/codex-native-paths.test.ts
t head pi-envoy src/host-records-native.test.ts
git apply --recount no.patch 2>/dev/null || patch -p1 < no.patch
t not-counted envoy-client $H
