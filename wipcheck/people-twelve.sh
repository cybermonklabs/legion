#!/usr/bin/env bash
# the control of TestARevocationStopsEveryHolderWithinTenSeconds: 12 s for the cap, the accepted range and the fixture's cap
set -uo pipefail; E=packages/envoy
sed -i 's/^const MaxValidFor = 6 \* time.Second$/const MaxValidFor = 12 * time.Second/; s/^const MaxAcceptedValidFor = 8 \* time.Second$/const MaxAcceptedValidFor = 12 * time.Second/' $E/internal/cipher/oauthwire/oauthwire.go
sed -i 's/validForCap  = 6 \* time.Second/validForCap  = 12 * time.Second/' $E/internal/cipher/ciphertest/validfor.go
git diff --stat | cat; git diff -U0 | grep '^[-+]const\|^[-+].*validForCap'
go -C $E test -tags testhooks -count=1 -v -timeout 10m -run '^TestARevocationStopsEveryHolderWithinTenSeconds$' ./cmd/cipherd; echo "TWELVE_EXIT $?"
git checkout -q -- $E; go -C $E test -tags testhooks -count=1 -v -timeout 10m -run '^TestARevocationStopsEveryHolderWithinTenSeconds$' ./cmd/cipherd; echo "UNCHANGED_EXIT $?"
