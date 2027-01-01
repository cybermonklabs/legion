#!/usr/bin/env bash
# people-lossnotes-name.sh: vets and tests of the sender of the notes and of the worker that runs it
( cd packages/envoy && for tags in "" testhooks; do go vet -tags "$tags" ./internal/dispatch/access/... ./cmd/dispatch ./internal/lossdispatchtest ./internal/cipher/wire ./internal/dispatch/cipher ./cmd/cipherd >/tmp/vet.log 2>&1; echo "vet [$tags] $?"; grep -v "^go: down" /tmp/vet.log; done )
bash "$(dirname "$0")/people-gotest.sh" -count=1 ./internal/dispatch/access/lossnotes ./internal/lossdispatchtest ./internal/dispatch/cipher
bash "$(dirname "$0")/people-gotest.sh" -count=1 -run 'AccessLoss|Role|Loss' ./cmd/dispatch
