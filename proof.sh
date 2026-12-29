#!/usr/bin/env bash
# Vets every package that H1 changes, and those that use what it changes.
go -C packages/daemon vet ./internal/intake ./internal/record ./internal/testnats ./internal/fault ./internal/admit ./internal/daemon ./internal/api ./internal/projection ./internal/store ./internal/natsauth ./internal/workflow; a=$?
go -C packages/envoy vet ./subjectforms ./internal/config ./internal/dispatch/mergebot; b=$?
[ -z "$(gofmt -l $(git show --format= --name-only --diff-filter=AM HEAD -- '*.go'))" ]; c=$?
echo "== vet daemon $a, envoy $b, gofmt $c"; exit $((a+b+c))
