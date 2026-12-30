#!/usr/bin/env bash
# people-accounts-login.sh [pattern]: the login service, its settings, its program and the test login, both build modes.
cd packages/envoy || exit 1
P="./internal/cipher/natscallout ./internal/cipher/config ./internal/cipher/sessionpath ./internal/testnats/cmd/calloutd ./natslayout/... ./natscred ./natsgrant"
go build ./cmd/cipherd ./internal/testnats/cmd/calloutd ./internal/cipher/... || exit 1
go vet -tags testhooks $P ./cmd/cipherd; a=$?
go vet $P ./cmd/cipherd; b=$?
go test -tags testhooks -count=1 -timeout 25m ${1:+-run "$1"} -skip "TestAnAnswerAimedAtACallThatChangesAStore|TestAMessageOfClientsArrivesOnceBesideTodaysStores" $P > /tmp/login.log 2>&1; c=$?
go test -tags testhooks -count=1 -timeout 25m -run 'TestTheBinaryCountsTheSessionsOnNative|TestNativeSessionsTakesNoArgument' -v ./cmd/cipherd >> /tmp/login.log 2>&1; d=$?
grep -E '^(ok|FAIL|---|panic| +--- (FAIL|PASS))|_test.go|Error|expected|actual|Messages|listA|extra' /tmp/login.log | cut -c1-500 | head -300
echo "vet with testhooks $a, without $b, tests $c, command $d"
exit $((a + b + c + d))
