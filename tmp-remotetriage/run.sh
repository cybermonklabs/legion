#!/usr/bin/env bash
# RemoteTriage's remote job: the full-bucket fence row with a stream-leader monitor, each try in a binary of its own.
cd packages/envoy || exit 1
go test -tags natslive -c -o /tmp/scan.test ./internal/fanout/scan/ || exit 1
cd internal/fanout/scan || exit 1
for i in $(seq 1 8); do
	echo "== TRY $i"
	/tmp/scan.test -test.count=1 -test.parallel=1 -test.timeout=240s -test.v -test.run '^TestAFullBucketHoldsOnlyThePartitionsMarkWork$/^the_fence_put_refused$' 2>&1
	echo "== EXIT $?"
done
echo "== DONE"
