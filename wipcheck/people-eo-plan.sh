#!/usr/bin/env bash
# people-eo-plan.sh: the tests of the shared read and of the ends with the race detector, and the faults of the plan and of the late one
set -uo pipefail; bad=0
go -C packages/envoy vet -tags testhooks ./internal/cipher/ends ./internal/cipher/logindb || bad=1
go -C packages/envoy test -race -tags testhooks -count=200 -timeout 10m -run 'TestQuestions|TestNoQuestion|TestAQuestion|TestAReadThat|TestAFailedRead' ./internal/cipher/logindb 2>&1 | tail -40 | cut -c1-400; rc=${PIPESTATUS[0]}; echo "EO_UNIT_EXIT $rc"; [ "$rc" = 0 ] || bad=1
go -C packages/envoy test -race -tags testhooks -count=10 -timeout 10m ./internal/cipher/ends ./internal/cipher/natshold 2>&1 | tail -60 | cut -c1-400; rc=${PIPESTATUS[0]}; echo "EO_ENDS_EXIT $rc"; [ "$rc" = 0 ] || bad=1
bash wipcheck/why.sh nats-people-ends-plan-of-an-empty-table nats-people-together-late-one-joins || bad=1
exit "$bad"
