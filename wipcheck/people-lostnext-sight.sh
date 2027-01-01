#!/usr/bin/env bash
# people-lostnext-sight.sh: the served test of who finds an agent whose token lost a project, whole, then the planted fault of each way to record its use
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0; go -C packages/envoy vet -tags testhooks ./internal/dispatch/api/tests/conversations; rc=$?; echo "SIGHT_VET_EXIT $rc"; [ $rc = 0 ] || bad=1
go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -v -run '^TestAFullMemberSeesTheAgentsThatNeverUsedAPrivateProject$' ./internal/dispatch/api/tests/conversations 2>&1 | grep -aE '^ *--- |_test\.go:[0-9]+:|^ok|^FAIL|^panic' | grep -av 'cloned from' | cut -c1-500; rc=${PIPESTATUS[0]}; echo "SIGHT_TEST_EXIT $rc"; [ $rc = 0 ] || bad=1
bash wipcheck/people-lostnext-faults.sh the-proven-way-keeps-no-lost-project the-named-way-keeps-no-lost-project; rc=$?; echo "SIGHT_FAULTS_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "NEXT_SIGHT_EXIT $bad"; exit $bad
