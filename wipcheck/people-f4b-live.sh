#!/usr/bin/env bash
# people-f4b-live.sh [FAULT...]: the live loss case, its time, and the faults that it has to catch
set -uo pipefail
export GOMAXPROCS=8
for tag in none testhooks; do
  flags=(); [ "$tag" = none ] || flags=(-tags "$tag")
  go -C packages/envoy vet "${flags[@]}" ./cmd/cipherd
  rc=$?; printf 'F4B_LIVE_VET_%s_EXIT %d\n' "$tag" "$rc"; [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 -timeout 180s -json -run '^(TestDispatchLossCutsOnlyAffectedConnections)$' ./cmd/cipherd >"$TMPDIR/people-f4b-live.json"
rc=$?
grep -E '"Output":"(--- |ok|FAIL|panic|testwait| +[a-z_]+_test.go)' "$TMPDIR/people-f4b-live.json" | sed -E 's/.*"Output":"(.*)\\n".*/\1/' | grep -vE '> (POST|PUT|GET) ' | cut -c1-600
printf 'F4B_LIVE_TEST_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
bash packages/envoy/scripts/database-skips.sh --report "$TMPDIR/people-f4b-live.json" --package github.com/sjawhar/envoy/cmd/cipherd '-run=^(TestDispatchLossCutsOnlyAffectedConnections)$'
rc=$?; printf 'F4B_LIVE_SKIPS_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
[ $# = 0 ] && exit 0
bash wipcheck/why.sh "$@"
rc=$?; printf 'F4B_LIVE_CONTROLS_EXIT %d\n' "$rc"; exit "$rc"
