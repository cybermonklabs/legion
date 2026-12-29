#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
for tag in none testhooks; do
  flags=(); [ "$tag" = none ] || flags=(-tags "$tag")
  go -C packages/envoy vet "${flags[@]}" ./internal/login/people
  rc=$?; printf 'F4B_LOOP_VET_%s_EXIT %d\n' "$tag" "$rc"; [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 -json -timeout 60s -run '^(TestTheFollower.*|TestTheFollowersContactCountsFromTheSend|TestAQuestion.*|TestAnAnswerThatContradictsIsToldAtOnceAndChangesNothing)$' ./internal/login/people | tee "$TMPDIR/people-f4b-loop.json"
rc=${PIPESTATUS[0]}; printf 'F4B_LOOP_TEST_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
bash packages/envoy/scripts/database-skips.sh --report "$TMPDIR/people-f4b-loop.json" --package github.com/sjawhar/envoy/internal/login/people --run-pattern '^(TestTheFollower.*|TestTheFollowersContactCountsFromTheSend|TestAQuestion.*|TestAnAnswerThatContradictsIsToldAtOnceAndChangesNothing)$'
