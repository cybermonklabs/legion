#!/bin/bash
# INFRA-7437 throwaway, never merged: holds main's owner lock once for the head's decode-cap row
# that SPELLINGJOB_MAIN_HOLD names (decode-cap/closed or decode-cap/open), as the head's
# SPELLINGJOB_MAIN_HOLD_COMMAND runs it between its own writes: prints main's ZZMAIN line on stderr
# and its hold in milliseconds on stdout. It builds main's docs test binary once, at ZZ_MAIN_BIN
# (default /work/out/main-docs.test).
set -o pipefail
cd "$(dirname "$0")" || exit 1
case $SPELLINGJOB_MAIN_HOLD in
decode-cap/closed) open=false ;;
decode-cap/open) open=true ;;
*) echo "zz_mainhold_once.sh: no main write for '$SPELLINGJOB_MAIN_HOLD'" >&2; exit 2 ;;
esac
bin=${ZZ_MAIN_BIN:-/work/out/main-docs.test}
if [ ! -x "$bin" ]; then
	mkdir -p "$(dirname "$bin")" && GOWORK=off go test -c -o "$bin" ./internal/dispatch/docs/ >&2 || exit 1
fi
log=$(mktemp)
if ! (cd internal/dispatch/docs && ZZ_ROOM_OPEN=$open "$bin" -test.count=1 -test.v -test.timeout=30m -test.run '^TestZZMainHoldOfTheDecodeCapRows$') >"$log" 2>&1; then
	cat "$log" >&2
	exit 1
fi
grep '^ZZMAIN decode-cap' "$log" >&2
sed -n 's/^ZZMAIN decode-cap .*hold_ms=\([0-9.]*\).*/\1/p' "$log" | tail -1
rm -f "$log"
