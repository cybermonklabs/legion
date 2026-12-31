#!/usr/bin/env bash
# people-shared-3.sh: the broker's tests of a sign-in, of the paths, the lists and the login's database, and the callout's package
set -uo pipefail
export GOMAXPROCS=8
cd packages/envoy
grep -n '^const batchesAtOnce' internal/cipher/logindb/writes.go
names=$(cd cmd/cipherd && grep -hoE '^func (Test\w+)' $(ls *_test.go | grep -E 'session_(paths|lists|access)|login_|people|connection_cut_test') | sed 's/func //' | sort -u | paste -sd'|')
go test -tags testhooks -count=1 -timeout 45m -run "^($names)\$" ./cmd/cipherd/ > /tmp/broker.log 2>&1; printf 'SHARED_BROKER_EXIT %d\n' "$?"
grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' /tmp/broker.log | cut -c1-300 | head -n 60
go test -tags testhooks -count=1 -timeout 20m ./internal/cipher/natscallout/ ./internal/login/people/... ./internal/cipher/oauth/ > /tmp/callout.log 2>&1; printf 'SHARED_CALLOUT_EXIT %d\n' "$?"
grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+: ' /tmp/callout.log | cut -c1-300 | head -n 60
echo SHARED_DONE
