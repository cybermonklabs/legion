#!/bin/bash
# The fast part of faults.sh: vet and the tests of the harness's packages, without race and without the faults.
cd packages/envoy || exit 1
gofmt -l internal/fanout
go vet ./internal/fanout/fanouttest/... && go vet -tags natslive ./internal/fanout/fanouttest/ || exit 1
go test -count=1 -tags natslive -timeout 20m ./internal/fanout/fanouttest/ 2>&1 | grep -v 'INFO envoy nats' | cut -c1-500 | tail -80; a=${PIPESTATUS[0]}
go test -count=1 -skip '^TestPace$' ./internal/fanout/fanouttest/pace/ ./internal/fanout/fanouttest/cmd/pace/ 2>&1 | cut -c1-500 | tail -60; b=${PIPESTATUS[0]}
echo "exit $a $b"; exit $((a + b))
