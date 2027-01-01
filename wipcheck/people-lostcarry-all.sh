#!/usr/bin/env bash
# people-lostcarry-all.sh BASE: the Bazel targets of people-lostnext-all.sh, with BASE as the base of the migrations, and those that the redirect repair and main's rule for a repeated result reach
L=$(cat wipcheck/people-lostnext-bz1.sh wipcheck/people-lostnext-bz4.sh | grep -oE '//[A-Za-z0-9_/.:-]*' | sort -u); D=//packages/envoy/internal/dispatch; A=$D/api/tests; bad=0
JOBS=4 bash wipcheck/people-losscipher-bazel.sh "$1" -- $L $A/going/... $A/rest/... $A/documents/... $A/search/... $A/issues/... $A/conversations/... $A/routes/... $A/access/... $D/access/... $D/model/... $D/cipher/... //packages/envoy-client:all //packages/envoy/cmd/architecture-check/... //packages/envoy/scripts:airlock_mutants_apply_test -$A/access:access_test -$A/search:search_test_shard_3 || bad=1
JOBS=2 bash wipcheck/people-inboxes-bazel.sh $A/access:access_test $A/search:search_test_shard_3 || bad=1
echo "CARRY_ALL_EXIT $bad"; exit $bad
