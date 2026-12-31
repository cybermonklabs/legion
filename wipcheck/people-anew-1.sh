#!/usr/bin/env bash
# people-anew-1.sh: vet in both build modes on the packages of the shared commit and each that imports them, then their tests, the nearest three times with the race detector
set -uo pipefail
export GOMAXPROCS=8
cd packages/envoy
C=github.com/sjawhar/envoy/internal/cipher
P=$(go list -tags testhooks -test -f '{{.ImportPath}} {{join .Deps " "}}' ./cmd/... ./internal/... 2>/dev/null | grep -E "$C/(logindb|sessionpath|sessionlist|natscallout)( |\$)" | cut -d' ' -f1 | sed 's/\.test$//' | grep -v '\[' | sort -u)
echo "ANEW_PACKAGES $(echo $P | wc -w): $(echo $P | sed 's,github.com/sjawhar/envoy/,,g')"
go vet $P > /tmp/vet.log 2>&1; printf 'ANEW_VET %d\n' "$?"; grep -v downloading /tmp/vet.log | head -n 40
go vet -tags testhooks $P > /tmp/vet.log 2>&1; printf 'ANEW_VET_HOOKS %d\n' "$?"; grep -v downloading /tmp/vet.log | head -n 40
show() { grep -aE '^\s*--- FAIL|^[a-z_/.]+\.go:[0-9]+:[0-9]+: |^(ok|FAIL|panic)|_test\.go:[0-9]+: |Error:|Messages:|expected|actual|DATA RACE|refused' "$1" | grep -vE '> (POST|PUT|GET) ' | cut -c1-300 | head -n 90; }
go test -tags testhooks -race -count=3 -timeout 12m -run 'EachPartItsTime|StandsStill|QuestionThatHangs|WaitForACommitHoldUp|PastTheBoundOnThose|OnePlaceAtATime|KeptNotHeldSession' -v ./internal/cipher/natscallout/ > /tmp/near.log 2>&1; printf 'ANEW_NEAR %d\n' "$?"
grep -aE '^--- |^    --- ' /tmp/near.log | cut -c1-200 | sed 's/ (.*//' | sort | uniq -c | head -n 60; show /tmp/near.log
go test -tags testhooks -race -count=3 -timeout 15m ./internal/cipher/logindb/ ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/ > /tmp/stores.log 2>&1; printf 'ANEW_STORES %d\n' "$?"; show /tmp/stores.log
go test -tags testhooks -count=1 -timeout 15m ./internal/cipher/natscallout/ ./internal/cipher/ends/ ./internal/cipher/closer/ ./internal/cipher/api/ ./internal/cipher/oauth/ > /tmp/callout.log 2>&1; printf 'ANEW_CALLOUT %d\n' "$?"; show /tmp/callout.log
go test -tags testhooks -count=1 -timeout 25m ./cmd/cipherd/ > /tmp/broker.log 2>&1; printf 'ANEW_BROKER %d\n' "$?"; show /tmp/broker.log
echo ANEW_DONE
