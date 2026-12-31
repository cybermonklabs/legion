#!/usr/bin/env bash
# people-redirect.sh: the broker follows no redirect from Dispatch: its planted fault, then the Bazel targets that the change reaches
bad=0; export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
go -C packages/envoy vet -tags testhooks ./internal/cipher/dispatchread/ ./internal/cipher/projectaccess/ ./internal/cipher/projectrepos/; rc=$?; echo "REDIRECT_VET_EXIT $rc"; [ $rc = 0 ] || bad=1
bash packages/envoy/scripts/airlock-mutants.sh nats-loss-dispatch-redirect-followed 2>&1 | cut -c1-500; rc=${PIPESTATUS[0]}; echo "REDIRECT_FAULT_EXIT $rc"; [ $rc = 0 ] || bad=1
E=//packages/envoy; C=$E/internal/cipher
JOBS=4 bash wipcheck/people-inboxes-bazel.sh --gazelle //:changelog_fragments_test //:gazelle_test $C/dispatchread/... $C/projectaccess/... $C/projectrepos/... $C/hold/... $C/enroll/... $E/ciphertest/... $E/scripts:airlock_mutants_apply_test //docs/site:broker_reference_test //docs/site:broker_refusals_test; rc=$?; echo "REDIRECT_BAZEL_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "REDIRECT_EXIT $bad"; exit $bad
