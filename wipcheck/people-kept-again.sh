#!/usr/bin/env bash
set -uo pipefail; export GOMAXPROCS=8; N='^TestAQuestionWhoseKeptConnectionTheBrokerClosesIsAskedAgain$'; P=./internal/ciphertoken
go -C packages/envoy vet -tags testhooks $P ./cmd/listener ./cmd/dispatch; echo "AGAIN_VET_EXIT $?"
go -C packages/envoy test -tags testhooks -count=30 -run "$N" $P 2>&1 | tail -5; echo "AGAIN_NEW_EXIT ${PIPESTATUS[0]}"
sed -i '/request.Header\[sendableAgain\] = nil/d' packages/envoy/internal/ciphertoken/introspect.go
go -C packages/envoy test -tags testhooks -count=1 -run "$N" $P 2>&1 | grep -E '_test.go|^ok|^FAIL|^---' | cut -c1-400; echo "AGAIN_RED_EXIT ${PIPESTATUS[0]} (1 is wanted)"
git checkout -q packages/envoy/internal/ciphertoken/introspect.go
go -C packages/envoy test -tags testhooks -count=1 -timeout 20m $P/... >/tmp/c.log 2>&1; echo "AGAIN_PKG_EXIT $? (3 tests need Quint)"; grep -E '^\s*--- FAIL|^ok|^FAIL' /tmp/c.log | cut -c1-200
