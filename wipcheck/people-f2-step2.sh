#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
printf 'F2_STEP2_HEAD %s\n' "$(git rev-parse HEAD)"
for tag in none testhooks; do
  if [ "$tag" = none ]; then go -C packages/envoy vet ./internal/login/people ./internal/login/people/rights ./internal/cipher/logindb ./internal/cipher/ends; else go -C packages/envoy vet -tags "$tag" ./internal/login/people ./internal/login/people/rights ./internal/cipher/logindb ./internal/cipher/ends; fi
  rc=$?
  printf 'F2_STEP2_VET_%s_EXIT %d\n' "$tag" "$rc"
  [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 -v ./internal/login/people ./internal/login/people/rights ./internal/cipher/logindb ./internal/cipher/ends
rc=$?
printf 'F2_STEP2_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-people-split-apply nats-people-stale-generation nats-people-receipt-time-contact nats-people-scan-only-first-snapshot nats-people-first-preparation-lost nats-people-early-usable-contact nats-people-cut-off-stops-polling nats-people-pre-restore-answer nats-people-member-loss-not-queued nats-people-hold-not-queued nats-people-contact-epoch-repeats nats-people-contact-loss-ignored nats-people-old-request-renews-contact
rc=$?
printf 'F2_STEP2_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
