#!/usr/bin/env bash
# people-eo-own.sh: the unit tests of the shared read with the race detector, and the tests of the packages that use it
set -uo pipefail
bad=0
go -C packages/envoy vet -tags testhooks ./internal/cipher/... ./cmd/cipherd/... 2>&1 | tail -30; echo "EO_VET_EXIT ${PIPESTATUS[0]}"
go -C packages/envoy test -race -tags testhooks -count=200 -timeout 10m -run 'TestQuestions|TestNoQuestion|TestAQuestion|TestAReadThat|TestAFailedRead' ./internal/cipher/logindb 2>&1 | head -60 | cut -c1-400; rc=${PIPESTATUS[0]}; echo "EO_UNIT_EXIT $rc"; [ "$rc" = 0 ] || bad=1
go -C packages/envoy test -tags testhooks -count=1 -timeout 15m ./internal/cipher/logindb ./internal/cipher/ends ./internal/cipher/natshold 2>&1 | tail -60 | cut -c1-400; rc=${PIPESTATUS[0]}; echo "EO_PACKAGES_EXIT $rc"; [ "$rc" = 0 ] || bad=1
bash wipcheck/people-eo-go.sh LIVE 'TestServicesThatSignIn|TestAReadThatHangs' ./cmd/cipherd || bad=1
exit "$bad"
