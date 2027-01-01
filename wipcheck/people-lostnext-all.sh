#!/usr/bin/env bash
# people-lostnext-all.sh: the Bazel parts that the follow-up to the lost projects reaches, in one go; the two targets that the 60 s limit hits on a full machine run after the others
L=$(cat wipcheck/people-lostnext-bz1.sh wipcheck/people-lostnext-bz4.sh | grep -oE '//[A-Za-z0-9_/.:-]*' | sort -u); A=//packages/envoy/internal/dispatch/api/tests; bad=0
JOBS=4 bash wipcheck/people-inboxes-bazel.sh --gazelle -- $L $A/going/... $A/rest/... $A/documents/... $A/search/... $A/issues/... $A/conversations/... //packages/envoy/internal/dispatch/access/... //packages/envoy/internal/dispatch/model/... //packages/envoy-client:all //packages/envoy/cmd/architecture-check/... -$A/access:access_test -$A/search:search_test_shard_3 || bad=1
JOBS=2 bash wipcheck/people-inboxes-bazel.sh $A/access:access_test $A/search:search_test_shard_3 || bad=1
echo "NEXT_ALL_EXIT $bad"; exit $bad
