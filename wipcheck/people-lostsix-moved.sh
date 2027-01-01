#!/usr/bin/env bash
# people-lostsix-moved.sh: the own test that #18680 moved to api/tests/issuestate, and its planted fault
echo "MOVED_TREE $(git rev-parse 'HEAD^{tree}')"; bad=0
bash wipcheck/people-lostsix-own.sh api/tests/issuestate; rc=$?; echo "MOVED_OWN_EXIT $rc"; [ "$rc" = 0 ] || bad=1
bash wipcheck/people-lostsix-faults.sh a-token-of-another-project-gets-the-roles-rights; rc=$?; echo "MOVED_FAULT_EXIT $rc"; [ "$rc" = 0 ] || bad=1
echo "MOVED_ALL_EXIT $bad"; exit $bad
