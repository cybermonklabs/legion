#!/usr/bin/env bash
# people-anew-gazelle.sh: whether Gazelle would still write another build file, and the tests of the package whose build file changed
exec bash wipcheck/people-inboxes-bazel.sh --gazelle //packages/envoy/internal/cipher/logindb:logindb_test
