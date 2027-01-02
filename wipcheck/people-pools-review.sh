#!/usr/bin/env bash
# people-pools-review.sh RUNS: vet, the test of the give-up with and without its 8 s, then people-pools-final.sh RUNS
set -uo pipefail
export GOMAXPROCS=8
T='^TestATokenRequestAtTheTestsGiveUpHasItsWholeTimeInTheBroker$'
( cd packages/envoy
  go vet -tags testhooks ./cmd/cipherd/ ./internal/cipher/logindb/; printf 'REVIEW_VET_testhooks %d\n' "$?"
  go vet ./cmd/cipherd/ ./internal/cipher/logindb/; printf 'REVIEW_VET_plain %d\n' "$?"
  one() { go test -tags testhooks -count=1 -v -run "$T" "$@" ./cmd/cipherd 2>&1 | grep -aE '^(--- |ok|FAIL|PASS)|_test\.go:'; }
  echo REVIEW_WITH; one
  echo REVIEW_NO_LIMIT; one -timeout 0
  sed -i 's/clock.DeadlineAt(end.Add(wire.OAuthDeadline), bounded)/clock.DeadlineAt(end.Add(0), bounded)/' cmd/cipherd/main_test.go
  git diff --stat | tail -n 1; echo REVIEW_WITHOUT; one; git checkout -- cmd/cipherd/main_test.go
)
bash wipcheck/people-pools-final.sh "$1"
