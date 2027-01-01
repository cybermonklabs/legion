#!/usr/bin/env bash
# people-eo-all.sh: the vets in the three modes, and each test of the packages that the change touches
set -uo pipefail
bad=0
if [ -e packages/envoy/internal/cipher/ends/zz_lost_test.go ]; then go -C packages/envoy test -tags testhooks -count=1 -v -run TestZZLost ./internal/cipher/ends 2>&1 | grep -aE 'LOST|^(ok|FAIL|panic)'; rm packages/envoy/internal/cipher/ends/zz_lost_test.go; fi
for tag in none testhooks "testhooks multiprocess"; do f=(); [ "$tag" = none ] || f=(-tags "$tag"); go -C packages/envoy vet "${f[@]}" ./internal/cipher/... ./cmd/cipherd/... 2>&1 | tail -20; rc=${PIPESTATUS[0]}; echo "EO_VET_${tag// /_}_EXIT $rc"; [ "$rc" = 0 ] || bad=1; done
go -C packages/envoy test -tags testhooks -count=1 -timeout 30m ./internal/cipher/ends ./internal/cipher/natshold ./internal/cipher/natscallout ./internal/cipher/logindb ./cmd/cipherd 2>&1 | grep -aE '^(--- |ok|FAIL|panic|#)|^ +--- FAIL|_test\.go:[0-9]+:|Error:' | grep -av 'cloned from\|CONNECT' | tail -70 | cut -c1-400; rc=${PIPESTATUS[0]}; echo "EO_ALL_EXIT $rc"; [ "$rc" = 0 ] || bad=1
exit "$bad"
