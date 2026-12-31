#!/usr/bin/env bash
# people-lostnext-review.sh: the row for a token of another project, red with the rule taken out for it, both vets of its packages, and the mutants' patches
bad=0; export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
D=internal/dispatch/api; R=packages/envoy/$D/core/issue_status_rights.go; T=TestManagingArchitectKeepsItsRefusalsInAnUnlistedProjectWhenItsTokenIsNotForTheProject
go -C packages/envoy list ./$D/core/... ./$D/tests/issues/... | sed "s/^/REVIEW_VETTED_none /"; go -C packages/envoy vet ./$D/core/... ./$D/tests/issues/...; rc=$?; echo "REVIEW_VET_none_EXIT $rc"; [ $rc = 0 ] || bad=1
go -C packages/envoy vet -tags testhooks ./$D/core ./$D/tests/issues; rc=$?; echo "REVIEW_VET_testhooks_EXIT $rc"; [ $rc = 0 ] || bad=1
t() { go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -v -run "^$T\$" ./$D/tests/issues >"$1" 2>&1; }
t /tmp/own.log; rc=$?; grep -aE '^(--- |ok|FAIL|panic)|_test\.go:[0-9]+: ' /tmp/own.log | grep -v 'cloned from' | cut -c1-400 | head -30; echo "REVIEW_CASES $(grep -ac '^    --- PASS' /tmp/own.log) pass, $(grep -ac '^    --- FAIL' /tmp/own.log) fail"; echo "REVIEW_TEST_EXIT $rc"; [ $rc = 0 ] || bad=1
python3 -I - $R <<'P' || bad=1
import sys
s=open(sys.argv[1]).read(); a='if err != nil || writer.CallerProject.Allows(step.Project) {'
assert s.count(a)==1; open(sys.argv[1],'w').write(s.replace(a,'if err != nil || writer.CallerProject.Allows(step.Project) || !writer.CallerProject.Lost() {'))
P
t /tmp/fault.log; rc=$?; grep -aE '^    --- FAIL|_test\.go:[0-9]+: ' /tmp/fault.log | grep -v 'cloned from' | cut -c1-330 | head -20; echo "REVIEW_FAULT_EXIT $rc (1 is right)"; [ $rc = 1 ] || bad=1
git checkout -q HEAD -- $R; git diff --quiet HEAD -- packages/envoy || { echo "REVIEW_NOT_RESTORED"; bad=1; }
JOBS=4 bash wipcheck/people-inboxes-bazel.sh //packages/envoy/scripts:airlock_mutants_apply_test || bad=1
echo "NEXT_REVIEW_EXIT $bad"; exit $bad
