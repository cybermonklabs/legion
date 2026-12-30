#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
printf 'F1_FINAL_HEAD %s\n' "$(git rev-parse HEAD)"
for tag in none testhooks; do
  if [ "$tag" = none ]; then
    go -C packages/envoy vet ./internal/login/people/rights ./internal/login/people
  else
    go -C packages/envoy vet -tags testhooks ./internal/login/people/rights ./internal/login/people
  fi
  rc=$?
  printf 'F1_VET_%s_EXIT %d\n' "$tag" "$rc"
  [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 -v ./internal/login/people/rights ./internal/login/people
rc=$?
printf 'F1_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/people-f1-controls.sh
rc=$?
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/people-f1-gazelle.sh
