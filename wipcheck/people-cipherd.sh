#!/usr/bin/env bash
# people-cipherd.sh: the whole package cmd/cipherd, and the revocation probe's own tests
set -uo pipefail
go -C packages/envoy test -tags testhooks -count=1 -timeout 30m ./scripts/testdata/revocation-probe 2>&1 | tail -5; printf 'CIPHERD_PROBE_EXIT %d\n' "${PIPESTATUS[0]}"
go -C packages/envoy test -tags testhooks -count=1 -timeout 40m ./cmd/cipherd 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$' | cut -c1-600; printf 'CIPHERD_ALL_EXIT %d\n' "${PIPESTATUS[0]}"
