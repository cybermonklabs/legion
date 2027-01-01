#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
faults=(packages/envoy/internal/login/people/testdata/mutants/nats-people-follower-*.patch)
for fault in "${faults[@]}"; do
  patch -p1 --dry-run --batch --forward -i "$fault" || exit "$?"
done
for tag in none testhooks; do
  flags=(); [ "$tag" = none ] || flags=(-tags "$tag")
  go -C packages/envoy vet "${flags[@]}" ./internal/login/people
  rc=$?; printf 'F4B_LOOP_VET_%s_EXIT %d\n' "$tag" "$rc"; [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 -json ./internal/login/people >"$TMPDIR/people-f4b-loop.json"
rc=$?
grep -E '"Output":"(--- |ok|FAIL| +[a-z_]+_test.go)' "$TMPDIR/people-f4b-loop.json" | sed -E 's/.*"Output":"(.*)\\n".*/\1/'
printf 'F4B_LOOP_TEST_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
bash packages/envoy/scripts/database-skips.sh --report "$TMPDIR/people-f4b-loop.json" --package github.com/sjawhar/envoy/internal/login/people
rc=$?; printf 'F4B_LOOP_SKIPS_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
for n in "${!faults[@]}"; do
  faults[n]="${faults[n]##*/}"
  faults[n]="${faults[n]%.patch}"
done
bash wipcheck/why.sh "${faults[@]}"
rc=$?; printf 'F4B_LOOP_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
