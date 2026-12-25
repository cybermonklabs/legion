#!/usr/bin/env bash
# 1755-restart-mark at its real base (INFRA-8446 tester): one forced run of the row's test with the kit applied,
# the implementer's command: go test -race -count=1 -v -timeout 3m -run '^TestAPublishOnALaneNoConsumerFiltersOnCountsNoRecipient$' ./cmd/listener/
set -euo pipefail
cd "$(git rev-parse --show-toplevel)/packages/envoy"
export CGO_ENABLED=1
exec go test -race -count=1 -v -timeout 3m -run '^TestAPublishOnALaneNoConsumerFiltersOnCountsNoRecipient$' ./cmd/listener/
