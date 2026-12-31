#!/usr/bin/env bash
# people-lossnotes-limits.sh: vets, the sender's tests ten times, the client, the worker, and each fault of the sender and the client
b=$(dirname "$0")
( cd packages/envoy && for tags in "" testhooks; do go vet -tags "$tags" ./internal/dispatch/access/... ./internal/dispatch/cipher ./internal/cipher/wire ./cipherwire ./cmd/dispatch ./internal/lossdispatchtest ./cmd/cipherd >/tmp/vet.log 2>&1; echo "vet [$tags] $?"; grep -v "^go: down" /tmp/vet.log; done )
bash "$b/people-gotest.sh" -count=10 ./internal/dispatch/access/lossnotes ./internal/dispatch/cipher ./internal/lossdispatchtest
bash "$b/people-gotest.sh" -count=1 -run 'AccessLoss|Role|Loss' ./cmd/dispatch
cd packages/envoy/internal/dispatch/access/testdata/mutants && f=$(grep -lE "^# package: ./internal/dispatch/(access/lossnotes|cipher)/" *.patch | sed 's/\.patch$//'); cd - >/dev/null
bash "$b/why.sh" $f; echo "faults $?"
