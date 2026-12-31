#!/usr/bin/env bash
# people-lost-arch.sh: the architect whose token lost the project: both vets, its tests with every other test of a status, a parent and a close, the losses' tests; then the new test on the code before the repair, which has to fail
set -uo pipefail; bad=0; export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
N=TestManagingArchitectKeepsItsRefusalsInAnUnlistedProjectWhenItsTokenLosesTheProject; D=./internal/dispatch
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" $D/... ./cmd/dispatch/...; rc=$?; echo "ARCH_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
go -C packages/envoy test -tags testhooks -count=1 -timeout 20m -v -run "^$N\$" $D/api/tests/issues >/tmp/new.log 2>&1; rc=$?; grep -aE '^ *--- |_test.go:|^(ok|FAIL|panic)' /tmp/new.log | cut -c1-300 | tail -70; echo "ARCH_NEW_EXIT $rc"; [ $rc = 0 ] || bad=1
go -C packages/envoy test -tags testhooks -count=1 -timeout 50m $D/api $D/api/core $D/api/tests/issues $D/api/tests/access $D/store >/tmp/all.log 2>&1; rc=$?; grep -aE '^(ok|FAIL|panic)|^ *--- FAIL|_test.go:' /tmp/all.log | cut -c1-400 | tail -60; echo "ARCH_ALL_EXIT $rc"; [ $rc = 0 ] || bad=1
patch -R -s -p1 < wipcheck/people-lost-arch.patch.sh || { echo ARCH_PATCH_FAILS; exit 2; }
go -C packages/envoy test -tags testhooks -count=1 -timeout 20m -v -run "^$N\$" $D/api/tests/issues >/tmp/red.log 2>&1; rc=$?; grep -aE '^ *--- FAIL|_test.go:|^(ok|FAIL|panic)' /tmp/red.log | cut -c1-330 | tail -60; echo "ARCH_RED_EXIT $rc (has to be 1)"; [ $rc = 1 ] || bad=1
echo "ARCH_EXIT $bad"; exit $bad
