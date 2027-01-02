set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
for p in envoy-client pi-shared claude-envoy pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-400 | head -6); done
grep -E '\.ts$' changed.txt | xargs bunx biome check --diagnostic-level=warn --max-diagnostics=none > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -aE 'lint/|assist/|format' /work/tmp/o | cut -c1-200 | head
t() { d=$1 f=$2; (cd packages/$d; timeout -k 2 200 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $f > /work/tmp/o 2>&1; s=$?; echo "CTL head $d $f exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:' /work/tmp/o | cut -c1-300 | sort -u | head -12); }
t envoy-client src/host/session-mail-host.test.ts; t envoy-client src/host/session-transport.test.ts
for f in $(cd packages/claude-envoy; grep '^packages/claude-envoy/tests/.*\.test\.ts$' ../../changed.txt | sed 's#packages/claude-envoy/##' | grep -v 'answers-claude\|-claude.test\|plugin-build'); do t claude-envoy $f; done
for f in $(grep '^packages/pi-envoy/.*\.test\.ts$' changed.txt | sed 's#packages/pi-envoy/##') src/host-records-stop-returns.test.ts; do t pi-envoy $f; done
