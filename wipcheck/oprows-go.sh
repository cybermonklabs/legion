#!/usr/bin/env bash
# oprows-go.sh REGEXP PACKAGE...: vet and run the named tests of packages of packages/envoy
run=$1; shift; cd packages/envoy || exit 1; bad=0
go vet -tags testhooks "$@" || bad=1; echo "=== vet tags=testhooks bad=$bad"
go test -tags testhooks -count=1 -timeout 15m -run "$run" "$@" 2>&1 | grep -vE ' INFO | WARN |^\s*$'
[ "${PIPESTATUS[0]}" = 0 ] || bad=1; echo "=== test bad=$bad"; exit $bad
