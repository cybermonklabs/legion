#!/usr/bin/env bash
# pkgs.sh MODULE PACKAGE...: go vet and go test of the packages of a module, tests with their databases. A vet that says nothing for 6 minutes is ended and made once more: `go` sometimes stands still at its start in a gVisor pod
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
m=$1; shift; bad=0; tags=${PKG_TAGS:-testhooks}
vet() { for try in 1 2 3; do timeout -k 10 360 go -C "$m" vet "$@" 2>&1; rc=$?; [ $rc = 124 ] || [ $rc = 137 ] || return $rc; echo "=== vet stood still, try $try"; done; return $rc; }
timeout 120 go -C "$m" mod download 2>&1 | tail -1
[ -n "${PKG_RUN:-}" ] || for t in "" "$tags"; do vet ${t:+-tags "$t"} "$@"; rc=$?; echo "=== vet tags=${t:-none} rc=$rc"; [ $rc = 0 ] || bad=1; done
go -C "$m" test ${tags:+-tags "$tags"} -count=1 -timeout ${PKG_TIMEOUT:-20m} ${PKG_RUN:+-v -run "$PKG_RUN"} ${PKG_SKIP:+-skip "$PKG_SKIP"} "$@" 2>&1; rc=$?; echo "=== test rc=$rc"; [ $rc = 0 ] || bad=1; exit $bad
