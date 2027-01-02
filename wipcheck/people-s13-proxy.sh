#!/usr/bin/env bash
# people-s13-proxy.sh: the whole package proxy, whose test of an ended account now gives its machine the subjects
set -uo pipefail
go -C packages/envoy test -tags testhooks -count=1 -timeout 30m ./internal/cipher/proxy 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$' | cut -c1-600; printf 'PROXY_EXIT %d\n' "${PIPESTATUS[0]}"
