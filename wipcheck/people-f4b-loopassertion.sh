#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
for tag in none testhooks; do
  flags=(); [ "$tag" = none ] || flags=(-tags "$tag")
  go -C packages/envoy vet "${flags[@]}" ./internal/login/people
  rc=$?; printf 'F4B_ASSERTION_VET_%s_EXIT %d\n' "$tag" "$rc"; [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 -json -run '^TestAnAnswerThatContradictsIsToldAtOnceAndChangesNothing$' ./internal/login/people | tee "$TMPDIR/people-f4b-assertion.json"
rc=${PIPESTATUS[0]}; printf 'F4B_ASSERTION_TEST_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
bash packages/envoy/scripts/database-skips.sh --report "$TMPDIR/people-f4b-assertion.json" --package github.com/sjawhar/envoy/internal/login/people '-run=^TestAnAnswerThatContradictsIsToldAtOnceAndChangesNothing$'
rc=$?; printf 'F4B_ASSERTION_SKIPS_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-people-follower-applies-contradiction
rc=$?; printf 'F4B_ASSERTION_CONTROL_EXIT %d\n' "$rc"
exit "$rc"
