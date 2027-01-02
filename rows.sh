set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
H=src/host/session-mail-host.test.ts S="packages/envoy-client/src/host/session-mail-words.ts packages/envoy-client/src/host/session-mail-host.test.ts"
u() { w=$1; shift; (cd packages/envoy-client; timeout -k 2 300 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $H "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:|^[-+] |^Received|^Expected' /work/tmp/o | cut -c1-300 | head -30 | sed 's/^/CTL   /'); }
(cd packages/envoy-client; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types exit $?"; grep 'error TS' /work/tmp/o | cut -c1-300 | head -4)
bunx biome check --diagnostic-level=warn --max-diagnostics=none $S > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -aE 'lint/|assist/' /work/tmp/o | cut -c1-200 | head
bunx biome check --write --diagnostic-level=warn --max-diagnostics=none $S > /work/tmp/o 2>&1; echo "CTL left exit $?"; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo; git checkout -q -- packages
u head
for n in no-limit twice any-name any-key any-number no-words; do python3 -I ctl.py $n || { echo "CTL $n not made"; continue; }; u $n -t "says how to catch up"; git checkout -q -- packages; done
