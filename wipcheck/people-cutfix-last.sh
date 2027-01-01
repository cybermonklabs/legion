#!/usr/bin/env bash
# people-cutfix-last.sh: the clean-up of the cut in its new form, the refusals' guide, the apply check, and the times of a login's end
set -uo pipefail; bad=0; C=./internal/cipher
go -C packages/envoy vet -tags testhooks $C/ends $C/natscallout || bad=1
go -C packages/envoy test -tags testhooks -count=1 -timeout 20m $C/ends $C/natscallout $C/logindb; rc=$?; echo "CUTFIX_LAST_GO_EXIT $rc"; [ $rc = 0 ] || bad=1
bash wipcheck/why.sh nats-cut-sweep-deletes-every-kind; rc=$?; echo "CUTFIX_LAST_FAULT_EXIT $rc"; [ $rc = 0 ] || bad=1
JOBS=2 bash wipcheck/people-inboxes-bazel.sh //docs/site:broker_refusals_test //:changelog_fragments_test //packages/envoy/scripts:airlock_mutants_apply_test //packages/envoy/internal/cipher/ends:all //packages/envoy/internal/cipher/natscallout:all; rc=$?; echo "CUTFIX_LAST_BAZEL_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "CUTFIX_LAST_EXIT $bad"; exit $bad
