#!/usr/bin/env bash
# oprows-link.sh REGEXP: vet and run the named tests of the hub link in both modules
run=$1; bad=0
one() { m=$1; shift; go -C "$m" vet -tags testhooks "$@" || bad=1; echo "=== vet $m bad=$bad"; go -C "$m" test -tags testhooks -count=1 -timeout 15m -run "$run" "$@" 2>&1 | grep -vE ' INFO | WARN |^\s*$'; [ "${PIPESTATUS[0]}" = 0 ] || bad=1; echo "=== test $m bad=$bad"; }
one packages/envoy ./natslayout ./natslayout/verify; one packages/envoy/infra ./core; exit $bad
