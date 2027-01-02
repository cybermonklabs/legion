# QUICK
set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
u() { w=$1 d=$2 f=$3; shift 3; (cd packages/$d; timeout -k 2 300 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline $f "$@" > /work/tmp/o 2>&1; s=$?; echo "CTL $w $d $f exit $s $(grep -cE '^\(pass\)' /work/tmp/o) pass $(grep -cE '^\(fail\)' /work/tmp/o) fail"; [ $s = 0 ] || grep -E '^\(fail\)|^error:|^[-+] |^Received|^Expected' /work/tmp/o | cut -c1-300 | head -24 | sed 's/^/CTL   /'); }
H=src/host/session-mail-host.test.ts O=src/host-records-native.test.ts
u head envoy-client $H -t "silence|whole list of a session that"; u head pi-envoy $O -t "an outage of the session|whole list of a session that"
for p in envoy-client pi-envoy; do (cd packages/$p; bun run typecheck > /work/tmp/o 2>&1; echo "CTL types $p exit $?"; grep 'error TS' /work/tmp/o | cut -c1-300 | head -4); done
S="packages/envoy-client/src/host/session-mail-host.ts packages/envoy-client/src/host/saved-follows.ts packages/envoy-client/$H packages/pi-envoy/$O"
bunx biome check --diagnostic-level=warn --max-diagnostics=none $S > /work/tmp/o 2>&1; echo "CTL biome exit $?"; grep -aE 'lint/|assist/' /work/tmp/o | cut -c1-200 | head
bunx biome check --write --diagnostic-level=warn --max-diagnostics=none $S > /work/tmp/o 2>&1; echo "CTL left exit $?"; echo "LAY $(git diff -- packages | gzip -9 | base64 -w0)" | fold -w 180; echo; git checkout -q -- packages
k() { python3 -I ctl.py $1 || { echo "CTL $1 not made"; return; }; u $1 envoy-client $H -t "silence|whole list of a session that"; u $1 pi-envoy $O -t "an outage of the session|whole list of a session that"; git checkout -q -- packages; }
k untrue-note; [ ! -f quick ] || exit 0
for n in any-in-hand no-news lost-list lost-too any-relay names-too; do k $n; done
u head envoy-client $H; u head pi-envoy $O
