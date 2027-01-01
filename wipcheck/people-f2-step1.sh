#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
printf 'F2_STEP1_HEAD %s\n' "$(git rev-parse HEAD)"
for tag in none testhooks; do
  if [ "$tag" = none ]; then go -C packages/envoy vet ./internal/cipher/sessionlist; else go -C packages/envoy vet -tags "$tag" ./internal/cipher/sessionlist; fi
  rc=$?
  printf 'F2_STEP1_VET_%s_EXIT %d\n' "$tag" "$rc"
  [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 -v ./internal/cipher/sessionlist
rc=$?
printf 'F2_STEP1_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-session-list-compares-retained-request nats-session-list-effective-change-keeps-id nats-session-list-effective-change-shortens-reservation nats-session-list-old-writer-keeps-requested
rc=$?
printf 'F2_STEP1_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
