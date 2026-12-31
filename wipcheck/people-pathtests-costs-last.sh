#!/usr/bin/env bash
# people-pathtests-costs-last.sh: the use costs' test on the final tree, and its two planted faults
set -uo pipefail
(cd packages/envoy && go vet -tags testhooks ./internal/cipher/oauthstore/ && go test -tags testhooks -count=10 -run '^(TestAMeasurement|TestACostThat)' ./internal/cipher/oauthstore/ && go test -race -tags testhooks -count=3 -run '^(TestAMeasurement|TestACostThat)' ./internal/cipher/oauthstore/ && go test -tags testhooks -timeout 20m ./internal/cipher/oauthstore/) 2>&1 | tail -20; c=${PIPESTATUS[0]}
bash wipcheck/why.sh nats-sweep-use-costs-confirmed-past-their-page nats-sweep-use-costs-deleted-past-their-page; u=$?
bash wipcheck/people-air-bazel.sh //:gazelle_test //packages/envoy/internal/cipher/oauthstore:oauthstore_test //packages/envoy/scripts:airlock_mutants_apply_test
echo "PATHTESTS_LAST_EXIT tests $c faults $u"; exit $((c+u))
