#!/bin/bash
# long.sh: the play on filled stores with the whole rest, after which the servers must read old blocks from the disk.
cd packages/envoy || exit 1
go test -count=1 -tags natslive -timeout 15m -v -run '^TestARunOnFilledStoresKnowsThemAndReadsTheirOldBlocks$' ./internal/fanout/fanouttest/pace/ -filled-rest=130s > /tmp/long.out 2>&1; code=$?
grep -v 'INFO envoy nats\|WARN fanout\|^=== ' /tmp/long.out | grep -E '^ok|FAIL|--- |_test.go|read from the disk|quiet|took:|old, first|answered' | cut -c1-700
echo "LONG exit $code"; exit $code
