#!/usr/bin/env bash
# people-testercases.sh: the tester's own cases of the three findings, with the real programs
set -uo pipefail; export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
go -C packages/envoy test -tags testhooks -v -count=1 -timeout 40m -run '^TestTester(ARetiredLoginAndThenALoss|AYesOfSomethingInBetween|ALimitedPersonWhileDispatchFailsOddly)$' ./cmd/cipherd >/tmp/t.log 2>&1; rc=$?
grep -E 'SEEN|MET|UNMET|UNKNOWN|^(ok|FAIL|panic)|--- (PASS|FAIL)' /tmp/t.log | cut -c1-420; echo "TESTERCASES_EXIT $rc"; exit $rc
