#!/usr/bin/env bash
# people-moment-name.sh: the words in the name of a login program's connection and the start's refusals, both build modes.
cd packages/envoy || exit 1
go vet -tags testhooks ./natslayout ./internal/cipher/natscallout ./cmd/cipherd; a=$?
go vet ./natslayout ./internal/cipher/natscallout ./cmd/cipherd; b=$?
go test -tags testhooks -count=1 -timeout 15m -v -run 'TestAConnectionsName|TestAListOfKinds|TestTheServerListsAnAuthProcess|TestASessionOnNativeWaits' ./natslayout ./internal/cipher/natscallout > /tmp/name.log 2>&1; c=$?
go test -tags testhooks -count=1 -timeout 15m -v -run 'TestTheStartRefusesSessionPathSettings|TestTheHubListsWhichAuthProcess|TestABrokerThatOffersNative' ./cmd/cipherd >> /tmp/name.log 2>&1; d=$?
grep -E '^(ok|FAIL|---|panic| +--- (FAIL|PASS|SKIP))|_test.go|Error|expected|actual|Messages' /tmp/name.log | cut -c1-420 | head -260
cd ../..; bash wipcheck/people-moment-before.sh; e=$?
echo "vet with testhooks $a, without $b, words $c, program $d, the reader before $e"; exit $((a + b + c + d + e))
