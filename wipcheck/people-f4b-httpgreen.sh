#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
for tag in none testhooks; do
  flags=''; [ "$tag" = none ] || flags="-tags=$tag"
  go -C packages/envoy vet $flags ./internal/cipher/projectaccess/... ./internal/cipher/dispatchread
  rc=$?
  printf 'F4B_HTTP_VET_%s_EXIT %d\n' "$tag" "$rc"
  [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 -v ./internal/cipher/projectaccess/... ./internal/cipher/dispatchread
rc=$?
printf 'F4B_HTTP_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-people-list-lock-is-outage nats-people-list-body-is-unbounded nats-people-list-question-is-get nats-people-list-empty-answer-counts
rc=$?
printf 'F4B_HTTP_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
