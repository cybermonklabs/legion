#!/usr/bin/env bash
# people-cut2-live.sh PATTERN: vet of the command in both build modes, the config's tests, then the named tests of the command with their own words on times
set -uo pipefail; export GOMAXPROCS=12
for tags in '' testhooks; do go -C packages/envoy vet -tags "$tags" ./cmd/cipherd ./internal/cipher/config 2>&1 | grep -v 'downloading' | cut -c1-300 | head -40; echo "CUT2_VET_${tags:-none}_EXIT ${PIPESTATUS[0]}"; done
go -C packages/envoy test -count=1 -timeout 5m ./internal/cipher/config 2>&1 | grep -aE '^ *--- FAIL|^(ok|FAIL|panic)|\.go:[0-9]+:' | cut -c1-300 | head -30; echo "CUT2_CONFIG_EXIT ${PIPESTATUS[0]}"
bash wipcheck/people-sets-live.sh "$1"; rc=$?
grep -aE 'were ready after|cut after|was over after|was cut [0-9]|longest|looks? took' /tmp/o.log | cut -c1-240 | head -60
echo "CUT2_LIVE_EXIT $rc"; exit $rc
