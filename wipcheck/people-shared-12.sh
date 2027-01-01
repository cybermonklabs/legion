#!/usr/bin/env bash
# people-shared-12.sh: vet in both build modes for each package that the shared commit reaches, then its tests
set -uo pipefail
export GOMAXPROCS=8
cd packages/envoy
P="./internal/cipher/logindb/ ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/ ./cmd/cipherd/ ./internal/cipher/api/ ./internal/cipher/config/ ./internal/cipher/ends/ ./internal/cipher/natscallout/ ./internal/cipher/natshold/ ./internal/cipher/oauth/ ./internal/cipher/store/storetest/ ./internal/login/people/..."
go vet $P; printf 'SHARED_VET %d\n' "$?"
go vet -tags testhooks $P; printf 'SHARED_VET_HOOKS %d\n' "$?"
go test -tags testhooks -race -count=3 -timeout 8m -v ./internal/cipher/logindb/ > /tmp/logindb.log 2>&1; printf 'SHARED_LOGINDB_EXIT %d\n' "$?"
grep -aE '^\s*--- |^(ok|FAIL|panic)|_test\.go:[0-9]+: |DATA RACE' /tmp/logindb.log | cut -c1-300 | head -n 160
go test -tags testhooks -count=1 -timeout 10m ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/ ./internal/cipher/natscallout/ ./internal/cipher/oauth/ ./internal/login/people/... > /tmp/stores.log 2>&1; printf 'SHARED_STORES_EXIT %d\n' "$?"
grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' /tmp/stores.log | cut -c1-300 | head -n 40
names=$(cd cmd/cipherd && grep -hoE '^func (Test\w+)' $(ls *_test.go | grep -E 'session_(paths|lists|access)|login_|people|connection_cut_test') | sed 's/func //' | sort -u | paste -sd'|')
go test -tags testhooks -count=1 -timeout 12m -run "^($names)\$" ./cmd/cipherd/ > /tmp/broker.log 2>&1; printf 'SHARED_BROKER_EXIT %d\n' "$?"
grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' /tmp/broker.log | grep -vE '> (POST|PUT|GET) ' | cut -c1-300 | head -n 60
echo SHARED_DONE
