#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
printf 'F1_CONTROL_HEAD %s\n' "$(git rev-parse HEAD)"
bash wipcheck/why.sh nats-people-outsider-is-colleague nats-people-recreation-is-loss nats-people-unknown-is-full nats-people-unverified-source nats-people-unknown-words-hide-loss
rc=$?
printf 'F1_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
