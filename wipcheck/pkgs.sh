#!/usr/bin/env bash
# pkgs.sh MODULE PACKAGE...: go vet and go test of the packages of a module, tests with their databases
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
m=$1; shift; bad=0; tags=${PKG_TAGS:-testhooks}
for t in "" "$tags"; do go -C "$m" vet ${t:+-tags "$t"} "$@" 2>&1; rc=$?; echo "=== vet tags=${t:-none} rc=$rc"; [ $rc = 0 ] || bad=1; done
go -C "$m" test ${tags:+-tags "$tags"} -count=1 -timeout 40m "$@" 2>&1; rc=$?; echo "=== test rc=$rc"; [ $rc = 0 ] || bad=1; exit $bad
