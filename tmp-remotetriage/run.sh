#!/usr/bin/env bash
# RemoteTriage's remote job: the twin row's fix and control, then probed repros of the two end waits.
cd packages/envoy || exit 1
go test -tags natslive -c -o /tmp/scan.test ./internal/fanout/scan/ || exit 1
git -C ../.. apply packages/envoy/internal/fanout/controls/mm-vcopy-cr43-deposed-twin-applied.patch || exit 1
go test -tags natslive -c -o /tmp/scan-control.test ./internal/fanout/scan/ || exit 1
git -C ../.. apply -R packages/envoy/internal/fanout/controls/mm-vcopy-cr43-deposed-twin-applied.patch || exit 1
cd internal/fanout/scan || exit 1

run() {
	echo "== $1 $2 x$3"
	"$1" -test.count="$3" -test.parallel=1 -test.timeout=1200s -test.v -test.run "$2" 2>&1
	echo "== EXIT $?"
}
run /tmp/scan.test '^TestAWrittenBackCreateEndedByItsOwnersEnd$/^a_retried_create' 5
run /tmp/scan-control.test '^TestAWrittenBackCreateEndedByItsOwnersEnd$/^a_retried_create' 3
run /tmp/scan.test '^TestAFullBucketHoldsOnlyThePartitionsMarkWork$/^the_fence_put_refused$' 4
run /tmp/scan.test '^TestNoGateOnANeverOnStack$/^a_repair_rehearsed' 3
echo "== DONE"
