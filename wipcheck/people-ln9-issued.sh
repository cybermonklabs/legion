#!/usr/bin/env bash
# people-ln9-issued.sh: the vets, the own tests and the planted fault of the rule for an answer outside any project; Bazel runs the packages as a whole
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
echo "ISSUED_TREE $(git rev-parse 'HEAD^{tree}')"
bad=0; done_() { echo "ISSUED_$1_EXIT $2"; [ "$2" = 0 ] || bad=1; }
for tag in none testhooks "testhooks multiprocess"; do f=(); [ "$tag" = none ] || f=(-tags "$tag"); go -C packages/envoy vet "${f[@]}" ./... 2>&1 | tail -20; done_ "VET_${tag// /_}" "${PIPESTATUS[0]}"; done
bash wipcheck/people-lostnext8-own.sh; done_ OWN $?
go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -v -run 'TestAnAnswerGoesToTheCredentialThatAskedForIt' ./internal/dispatch/api/tests/going 2>&1 | grep -aE '^(--- |ok|FAIL|panic|#)|^ +--- FAIL|_test\.go:[0-9]+:' | grep -av 'cloned from' | cut -c1-400; done_ ANSWER "${PIPESTATUS[0]}"
bash wipcheck/why.sh nats-loss-question-reads-the-short-list; done_ FAULT $?
echo "ISSUED_GO_EXIT $bad"; exit $bad
