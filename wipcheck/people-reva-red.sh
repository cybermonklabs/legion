#!/usr/bin/env bash
# people-reva-red.sh [LIVE]: the repair's own tests in the packages it changes, and the live case of a held person
set -uo pipefail
export GOMAXPROCS=8
printf 'REVA_HEAD %s\n' "$(git rev-parse HEAD)"
shown() { grep -vE ' INFO | WARN | ERROR |nats\.conf|^\s*$|^=== |^\s*--- (PASS|SKIP)|^PASS$'; }
go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 10m \
  -run "${REVA_RUN:-.}" ./internal/cipher/oauthwire ./internal/cipher/oauth ./internal/cipher/sessionpath ./internal/cipher/sessionlist ./internal/cipher/natscallout ./internal/login/people/... 2>&1 | shown | cut -c1-600
printf 'REVA_UNIT_EXIT %d\n' "${PIPESTATUS[0]}"
[ $# = 0 ] || { go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -v -run "$1" ./cmd/cipherd 2>&1 | shown | tail -n 60 | cut -c1-700; printf 'REVA_LIVE_EXIT %d\n' "${PIPESTATUS[0]}"; }
