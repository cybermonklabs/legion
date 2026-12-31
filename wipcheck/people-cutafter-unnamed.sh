#!/usr/bin/env bash
# people-cutafter-unnamed.sh: the broker's lines for a server that its setting lacks, on a real hub
set -uo pipefail
go -C packages/envoy test -count=1 -tags testhooks -timeout 10m -v -run '^TestTesterAServerOutsideTheSettingIsToldOfOnce$' ./cmd/cipherd >/tmp/u.log 2>&1; rc=$?; grep -aE '^ *(--- |ok|FAIL|PASS|panic)|SEEN \||UNMET \||_test\.go:[0-9]+' /tmp/u.log | cut -c1-420 | head -60; echo "CUTAFTER_UNNAMED_EXIT $rc"; exit $rc
