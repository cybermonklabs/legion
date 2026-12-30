#!/usr/bin/env bash
# people-accounts-around.sh: vet of both modules in both build modes, and the tests of the packages around the accounts' change.
root=$PWD; cd packages/envoy || exit 1
go vet -tags testhooks ./...; a=$?; go vet ./...; b=$?
cd infra || exit 1; go vet -tags testhooks ./...; c=$?; go vet ./...; d=$?
T="./barrierread/... ./staticcensus ./cmd/envoy-infra ./fanoutcmd ./aws/... ./host ./nats ./render ./buckets ./seed ./eventstore ./topology"
go test -tags testhooks -count=1 -timeout 25m $T > /tmp/around.log 2>&1; e=$?
cd .. && go test -tags testhooks -count=1 -timeout 25m ./internal/cipher/sessionpath ./internal/cipher/logindb ./internal/cipher/config ./internal/cipher/api ./internal/cipher/oauth ./internal/cipher/natshold ./internal/cipher/natscallout ./natslayout/... ./natsgrant ./staticcensus ./cmd/envoy-probe/... ./cmd/dispatch-grant ./natscensus >> /tmp/around.log 2>&1; f=$?
go test -tags testhooks -count=1 -timeout 25m -run 'Subcommand|NATS|Native|Hold|Settings' ./cmd/cipherd >> /tmp/around.log 2>&1; g=$?
grep -E '^(ok|FAIL|panic|--- FAIL| +--- FAIL)|no test files' /tmp/around.log | cut -c1-220
cd "$root" && bash packages/envoy/scripts/legacy-subjects-gate-reader.test.sh packages/envoy/scripts/lib/legacy-subjects-gate-publishers.jq packages/envoy/infra/core/testdata/authorization-*.golden > /tmp/gate.log 2>&1; h=$?; tail -n 3 /tmp/gate.log | cut -c1-300
[ $((e + f + g)) = 0 ] || { echo FULL-BEGIN; gzip -9c /tmp/around.log | base64 -w 180; echo FULL-END; }
echo "vet envoy $a $b, infra $c $d; tests infra $e, login $f, cipherd $g, gate $h"
exit $((a + b + c + d + e + f + g + h))
