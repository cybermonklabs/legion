#!/usr/bin/env bash
here=$(cd "$(dirname "$0")" && pwd)
g() { local n=$1; shift; bash "$here/people-gotest.sh" "$@" > /tmp/$n.out 2>&1; local a=$?; echo "${n}_EXIT $a"; grep -hE '^(ok|FAIL|---|panic)|_test\.go:[0-9]+' /tmp/$n.out /tmp/gotest.log 2>/dev/null | sort -u | cut -c1-300 | head -60; }
g FIRST -count=1 ./internal/cipher/oauthstore/ ./internal/cipher/oauth/
g LOSSHTTP -count=1 -run '^TestDispatchRemovalAndHoldStopHTTPWithinTenSeconds$' ./cmd/listener/
(cd packages/envoy && go build ./...); echo "BUILD_EXIT $?"
g TEST -count=1 ./internal/cipher/api/ ./internal/cipher/projectaccess/ ./internal/dispatch/cipher/ ./internal/dispatch/access/ ./internal/lossdispatchtest/
(cd packages/envoy && go vet -tags testhooks ./internal/cipher/... ./internal/dispatch/... ./cmd/... 2>&1 | cut -c1-300 | head -40; exit ${PIPESTATUS[0]}); echo "VET_EXIT $?"
