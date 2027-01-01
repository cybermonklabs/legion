#!/usr/bin/env bash
# oprows-hub.sh REGEXP: vet and run the named tests of the hub component, with and without natslive
run=$1; bad=0; cd packages/envoy/infra || exit 1
go vet -tags testhooks ./gcp ./provider || bad=1; go vet -tags testhooks,natslive ./gcp || bad=1; echo "=== vet bad=$bad"
go test -tags testhooks -count=1 -timeout 15m -run "$run" ./gcp ./provider 2>&1 | grep -vE ' INFO | WARN |^\s*$'; [ "${PIPESTATUS[0]}" = 0 ] || bad=1; echo "=== test bad=$bad"
go test -tags testhooks,natslive -count=1 -timeout 15m -run '^TestTheChartRendersBothSidesOfTheHubLink$' ./gcp 2>&1 | grep -vE ' INFO | WARN |^\s*$'; [ "${PIPESTATUS[0]}" = 0 ] || bad=1; echo "=== helm bad=$bad"; exit $bad
