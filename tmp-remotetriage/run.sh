#!/usr/bin/env bash
# RemoteTriage's remote job: the full-bucket fence row, each try in a binary of its own, with probes.
cd packages/envoy || exit 1
go test -tags natslive -c -o /tmp/scan.test ./internal/fanout/scan/ || exit 1
cd internal/fanout/scan || exit 1
for i in 1 2 3 4 5 6 7 8; do
	echo "== TRY $i"
	/tmp/scan.test -test.count=1 -test.parallel=1 -test.timeout=240s -test.v -test.run '^TestAFullBucketHoldsOnlyThePartitionsMarkWork$/^the_fence_put_refused$' 2>&1
	echo "== EXIT $?"
done
echo "== TWIN"
/tmp/scan.test -test.count=3 -test.parallel=1 -test.timeout=240s -test.v -test.run '^TestAWrittenBackCreateEndedByItsOwnersEnd$/^a_retried_create' 2>&1
echo "== EXIT $?"
echo "== DONE"
