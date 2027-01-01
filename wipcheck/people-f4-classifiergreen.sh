#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy vet -tags testhooks ./internal/cipher/projectaccess ./internal/cipher/hold
rc=$?
printf 'F4_CLASSIFIER_VET_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
go -C packages/envoy test -tags testhooks -count=1 ./internal/cipher/projectaccess/... ./internal/cipher/hold
rc=$?
printf 'F4_CLASSIFIER_TEST_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
bash wipcheck/why.sh nats-people-full-is-limited nats-people-restricted-is-full nats-people-workspace-none-is-limited nats-people-external-none-is-full nats-people-unanswered-is-limited nats-people-workspace-subdomains-are-full nats-people-workspace-empty-label-is-full nats-people-workspace-skips-normalization
rc=$?
printf 'F4_CLASSIFIER_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
