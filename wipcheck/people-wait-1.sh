#!/usr/bin/env bash
# people-wait-1.sh: vet in both build modes, then the tests nearest to the longer wait for a commit and to the clean-ups, three times with the race detector
set -uo pipefail
export GOMAXPROCS=8
cd packages/envoy
P="./internal/cipher/logindb/ ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/ ./cmd/cipherd/ ./internal/cipher/natscallout/ ./internal/cipher/store/storetest/ ./internal/cipher/ends/ ./internal/cipher/oauth/"
go vet $P > /tmp/vet.log 2>&1; printf 'WAIT_VET %d\n' "$?"; grep -v downloading /tmp/vet.log | head -n 40
go vet -tags testhooks $P > /tmp/vet.log 2>&1; printf 'WAIT_VET_HOOKS %d\n' "$?"; grep -v downloading /tmp/vet.log | head -n 40
show() { grep -aE '^\s*--- FAIL|^[a-z_/.]+\.go:[0-9]+:[0-9]+: |^(ok|FAIL|panic)|_test\.go:[0-9]+: |Error:|Messages:|expected|actual|DATA RACE|refused' "$1" | grep -vE '> (POST|PUT|GET) ' | cut -c1-300 | head -n 90; }
go test -tags testhooks -race -count=3 -timeout 12m -run 'TwoSlowCommits|DoesNotAnswerIsGivenUp|StandsStill|QuestionThatHangs|WaitForACommitHoldUp|PastTheBoundOnThose|OnePlaceAtATime|PartsTakeAllTheirTime|LeavesTimeForTheHoldRow|WaitsForASlot|YoungAnswer|KeptFullMember' -v ./internal/cipher/natscallout/ > /tmp/near.log 2>&1; printf 'WAIT_NEAR_EXIT %d\n' "$?"
grep -aE '^--- |^    --- ' /tmp/near.log | cut -c1-200 | sort | uniq -c | head -n 60; show /tmp/near.log
go test -tags testhooks -race -count=1 -timeout 12m ./internal/cipher/logindb/ ./internal/cipher/sessionlist/ ./internal/cipher/sessionpath/ > /tmp/stores.log 2>&1; printf 'WAIT_STORES_EXIT %d\n' "$?"; show /tmp/stores.log
go test -tags testhooks -count=1 -timeout 15m ./internal/cipher/natscallout/ ./internal/cipher/ends/ > /tmp/callout.log 2>&1; printf 'WAIT_CALLOUT_EXIT %d\n' "$?"; show /tmp/callout.log
names=$(cd cmd/cipherd && grep -hoE '^func (Test\w+)' $(ls *_test.go | grep -E 'session_(paths|lists|access)|login_|people|connection_cut_test') | sed 's/func //' | sort -u | paste -sd'|')
go test -tags testhooks -count=1 -timeout 15m -run "^($names)\$" ./cmd/cipherd/ > /tmp/broker.log 2>&1; printf 'WAIT_BROKER_EXIT %d\n' "$?"; show /tmp/broker.log
echo WAIT_DONE
