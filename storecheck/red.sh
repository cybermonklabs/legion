#!/usr/bin/env bash
# the new and changed live tests against the product before its fixes: each fault of the findings has to show
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"; unset NO_PROXY no_proxy
here=$(cd "$(dirname "$0")" && pwd); cd "$here/../packages/envoy" || exit 1
go vet ./cmd/cipherd ./internal/cipher/logindb ./internal/cipher/store/storetest; echo "=== vet rc=$?"
one() { echo "=== CASE $1"; go test -count=1 -v -timeout 5m -run "$2" ./cmd/cipherd > /tmp/one.log 2>&1; rc=$?; grep -E '^ *(---|ok|FAIL)|_test.go:[0-9]+: [^>]|panic|undefined|cannot use' /tmp/one.log | cut -c1-400 | head -60; echo "=== CASE $1 rc=$rc"; }
one all '^(TestTheAuthServiceStartsWhile.*|TestAFirstConnectionThat.*|TestAnOutageOfTheLogins.*|TestOneSlowRead.*|TestABrokerWithoutAHub.*|TestACallerThatHangsUp.*|TestTheCensusOf.*|TestLogUnusable.*|TestTheStoredSessionCensus.*|TestCountUnusable.*|TestEveryUse.*)$'
