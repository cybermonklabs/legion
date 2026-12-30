#!/bin/bash
# busy.sh <times>: the two filled plays again and again, while four writers keep the disk busy.
cd packages/envoy || exit 1
go test -c -tags natslive -o /tmp/pace.test ./internal/fanout/fanouttest/pace/ || exit 1
d=$(mktemp -d)
for i in 1 2 3 4; do (while :; do dd if=/dev/zero of=$d/$i bs=1M count=256 conv=fsync 2> /dev/null; done) & done
cd internal/fanout/fanouttest/pace || exit 1
for n in $(seq "$1"); do
  /tmp/pace.test -test.run 'TestARunOnFilled|TestARunEndsAfterTwo' -test.v > /tmp/o 2>&1; echo "TIME $n: exit $?"
  grep -v 'INFO envoy nats\|WARN fanout\|^=== ' /tmp/o | grep -E 'ended with|_test.go:[0-9]+|void|FAIL|--- PASS|took:|dead|panic' | cut -c1-1200
done
kill $(jobs -p)
