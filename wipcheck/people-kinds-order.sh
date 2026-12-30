#!/usr/bin/env bash
set -uo pipefail
cd packages/envoy
go vet -tags testhooks ./natslayout/ ./internal/cipher/config/ ./internal/cipher/natscallout/ ./internal/testnats/... ; echo "vet $?"
go test -tags testhooks -count=1 ./natslayout/ ./internal/cipher/config/ ./internal/cipher/natscallout/ ./internal/testnats/cmd/calloutd/ 2>&1 | tail -40; echo "test ${PIPESTATUS[0]}"
cd ../..
bash wipcheck/why.sh nats-kinds-the-job-before-the-readers nats-kinds-a-sender-before-the-sessions nats-kinds-the-daemons-wait-for-the-sessions nats-kinds-an-unknown-word-taken; echo "faults $?"
