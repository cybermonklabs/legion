#!/bin/bash
# run-oldblock.sh <wanted>: plays our writer on filled stores of three given servers, after a rest of 130 seconds. wanted is none (no old block may be read) or four.
set -uo pipefail
mkdir -p /tmp/server && tar xzf "$RT_INPUTS/nats-server" -C /tmp/server || exit 1
server=$(ls /tmp/server/*/nats-server) || exit 1
sha256sum "$RT_INPUTS/nats-server" "$server"; go version -m "$server" | grep vcs.revision
cd packages/envoy || exit 1
s=0
for want in ${WANT:-none}; do
  more=; [ "$want" = none ] && more=-reads-no-old-block
  go test -count=1 -tags natslive -timeout 15m -v -run '^TestARunOnFilledStoresKnowsThemAndReadsTheirOldBlocks$' ./internal/fanout/fanouttest/pace/ -filled-rest=130s -server-program="$server" $more > /tmp/long.out 2>&1; code=$?
  grep -v 'INFO envoy nats\|WARN fanout\|^=== ' /tmp/long.out | grep -E '^ok|FAIL|--- |_test.go|read from the disk|of these blocks|git commit|quiet|answered' | cut -c1-900
  echo "OLDBLOCK want=$want exit $code"; [ $code = 0 ] || s=1
done
exit $s
