#!/usr/bin/env bash
set -uo pipefail
cd packages/envoy
go vet ./internal/cipher/config/ ./cmd/cipherd/; echo "vet $?"
go vet -tags testhooks ./internal/cipher/config/ ./internal/cipher/sessionpath/ ./cmd/cipherd/; echo "vet testhooks $?"
go test -tags testhooks -count=1 ./internal/cipher/config/ 2>&1 | tail -30; echo "config ${PIPESTATUS[0]}"
go test -tags testhooks -count=1 -v -timeout 25m ./cmd/cipherd/ -run 'WithoutAHub|WithoutItsHub|Introspect|TheNATSAuthServiceAdmits|OnlyAListenerMayServe|ListenerServes|TestTheReleasedReader' 2>&1 | grep -E '^\s*(---|FAIL|ok|panic)|_test.go' | cut -c1-300; echo "cipherd ${PIPESTATUS[0]}"
