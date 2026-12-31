#!/usr/bin/env bash
# people-lostnext-all.sh: the Bazel parts that the follow-up to the lost projects reaches, in one go
L=$(cat wipcheck/people-lostnext-bz1.sh wipcheck/people-lostnext-bz4.sh | grep -oE '//[A-Za-z0-9_/.:-]*' | sort -u); A=//packages/envoy/internal/dispatch/api/tests
JOBS=4 exec bash wipcheck/people-inboxes-bazel.sh --gazelle $L $A/going/... $A/rest/... $A/documents/... $A/search/... $A/issues/... //packages/envoy-client:all //packages/envoy/cmd/architecture-check/...
