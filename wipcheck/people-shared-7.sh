#!/usr/bin/env bash
# people-shared-7.sh: vet, then the tests of the shared commit and of both clean-ups, with the race detector
set -uo pipefail
export GOMAXPROCS=8
cd packages/envoy
P="./internal/cipher/logindb/ ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/ ./cmd/cipherd/"
go vet $P; printf 'SHARED_VET %d\n' "$?"
go vet -tags testhooks $P; printf 'SHARED_VET_HOOKS %d\n' "$?"
go test -tags testhooks -race -count=3 -timeout 8m -v ./internal/cipher/logindb/ > /tmp/logindb.log 2>&1; printf 'SHARED_LOGINDB_EXIT %d\n' "$?"
grep -aE '^\s*--- |^(ok|FAIL|panic)|_test\.go:[0-9]+: |Error|expected|actual|DATA RACE' /tmp/logindb.log | cut -c1-300 | head -n 160
go test -tags testhooks -count=1 -timeout 8m ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/ > /tmp/stores.log 2>&1; printf 'SHARED_STORES_EXIT %d\n' "$?"
grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' /tmp/stores.log | cut -c1-300 | head -n 40
go test -tags testhooks -count=1 -timeout 5m -run '^TestThePathAndTheListOfASignInAreWrittenTogether$' ./cmd/cipherd/; printf 'SHARED_BOOT_EXIT %d\n' "$?"
echo SHARED_DONE
