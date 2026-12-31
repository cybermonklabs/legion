#!/usr/bin/env bash
# people-answer-set-tests.sh: vet in each build mode, the tests of each package reached, and the broker's own deadline test with the setting not handed to the client
bad=0
bash wipcheck/people-answer-vet.sh || bad=1
bash wipcheck/people-answer-cipherd.sh || bad=1
( cd packages/envoy && go test -tags testhooks -count=1 -timeout 20m $(grep -rl '"github.com/sjawhar/envoy/internal/cipher/ciphertest"\|"github.com/sjawhar/envoy/internal/cipher/projectaccess"\|"github.com/sjawhar/envoy/internal/cipher/hold"' --include=*.go internal/cipher internal/cipherclient internal/ciphertoken | xargs -n1 dirname | sort -u | sed 's,^,./,') )
rc=$?; echo "ANSWER_SET_PACKAGES_EXIT $rc"; [ "$rc" = 0 ] || bad=1
sed -i '/projectClient.RequireDeadline = cfg.HoldRequiresDeadline/d' packages/envoy/cmd/cipherd/main.go
( cd packages/envoy && go test -tags testhooks -count=1 -timeout 5m -run '^TestTheCompiledBrokerHoldsAHeldPerson$' ./cmd/cipherd/ 2>&1 | tail -n 15; exit "${PIPESTATUS[0]}" )
echo "ANSWER_SET_NOT_GIVEN_EXIT $? (1 is wanted)"
echo "ANSWER_SET_EXIT $bad"; exit $bad
