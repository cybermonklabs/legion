#!/usr/bin/env bash
# people-lostnext8-own-time.sh: both tests of the agents that a full member sees, each twice alone, with the two faults of the record that the new one has to catch
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
echo "OWNTIME_TREE $(git rev-parse 'HEAD^{tree}') cpus $(nproc)"; p=internal/dispatch/api/tests/conversations; bad=0
go -C packages/envoy vet -tags testhooks "./$p" ./internal/ciphertoken ./internal/dispatch/api/core ./internal/dispatch/api/tests/rest || bad=1
go -C packages/envoy test -tags testhooks -c -o /tmp/c.test "./$p" || exit 1
(cd packages/envoy/$p; for i in 1 2; do for k in TestAFullMemberFindsNoAgentWhoseTokenLostAPrivateProjectThatTheyAreNotOn TestAFullMemberSeesTheAgentsThatNeverUsedAPrivateProject; do
  /tmp/c.test -test.count=1 -test.v -test.run "^$k\$" >/tmp/c.log 2>&1; rc=$?; echo "TIME run $i rc $rc $(grep -a "^--- .*$k" /tmp/c.log)"; [ $rc = 0 ] || { grep -aE '_test\.go:[0-9]+:' /tmp/c.log | grep -v 'cloned from' | cut -c1-500 | head -20; }; done; done)
bash wipcheck/people-lostnext8-redirect.sh || bad=1
bash wipcheck/people-lostnext8-faults.sh the-proven-way-keeps-no-lost-project the-named-way-keeps-no-lost-project the-proven-way-takes-no-project || bad=1
bash wipcheck/why.sh nats-loss-introspection-redirect-followed; rc=$?; [ $rc = 0 ] || bad=1
echo "OWNTIME_EXIT $bad"; exit $bad
