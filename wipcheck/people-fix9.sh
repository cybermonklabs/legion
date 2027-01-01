#!/usr/bin/env bash
# people-fix9.sh: the tests of Dispatch's API that write a group; then the losses' rows on the group code before the repair, which have to fail
set -uo pipefail; bad=0; cd packages/envoy || exit 90; export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
T=./internal/dispatch/api/tests
go test -tags testhooks -v -count=1 -timeout 20m -run '^(TestAQuestionMapPollAnswers304UntilAnInputChanges|TestALostProjectTellsThePageToReadAgain|TestDeliveryRankRoutesUseTheCallersVisibleProjects|TestALimitedMemberReadsOnlyItselfAndTheOwner|TestAReader.*)$' $T/asks $T/conversations $T/delivery $T/issues $T/legion >/tmp/a.log 2>&1; rc=$?; grep -E '^(ok|FAIL|panic)|^--- |_test.go:.*want' /tmp/a.log | cut -c1-300 | head -50; echo "FIX groups in the API $rc"; [ $rc = 0 ] || bad=1
f=internal/dispatch/access/groups_testhooks.go; for p in out-of-a-group deleted-group; do (cd ../.. && git apply "packages/envoy/internal/dispatch/access/testdata/mutants/nats-loss-$p-writes-none.patch") || bad=1; done
git diff --stat -- $f | tail -1
go test -tags testhooks -count=1 -run '^TestEachWayToLoseAProjectWritesItsNote$' ./internal/dispatch/access >/tmp/r.log 2>&1; rc=$?; grep -E '^ *--- FAIL|the write.s notes|^(ok|FAIL)' /tmp/r.log | cut -c1-300; echo "FIX groups before the repair $rc (has to be 1)"; [ $rc = 1 ] || bad=1
echo "FIX9_EXIT $bad"; exit $bad
