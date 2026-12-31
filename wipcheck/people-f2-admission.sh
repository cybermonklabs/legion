#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
printf 'F2_ADMISSION_HEAD %s\n' "$(git rev-parse HEAD)"
P="./internal/login/people ./internal/login/people/rights ./internal/cipher/sessionpath ./internal/cipher/sessionlist ./internal/cipher/logindb ./internal/cipher/ends"
for tag in none testhooks; do
  if [ "$tag" = none ]; then go -C packages/envoy vet $P; else go -C packages/envoy vet -tags "$tag" $P; fi
  rc=$?
  printf 'F2_ADMISSION_VET_%s_EXIT %d\n' "$tag" "$rc"
  [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 $P
rc=$?
printf 'F2_ADMISSION_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-people-admission-ignores-applied-hash nats-people-admission-locks-applied-state nats-people-admission-reuses-old-view nats-people-admission-resets-contact-span nats-people-admission-resends-known-body nats-people-admission-trusts-cached-record nats-people-lost-contact-counts-again nats-people-restored-list-counts nats-people-early-usable-contact
rc=$?
printf 'F2_ADMISSION_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
