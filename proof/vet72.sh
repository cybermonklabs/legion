set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "=== head $(git rev-parse HEAD) $(date +%T)"
cd packages/envoy; D=./internal/dispatch
part() { local name=$1; shift; echo "=== $name $(date +%T)"; go test -json "$@" > "/tmp/$name.json" 2>&1; code=$?; echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1; }
N='^(TestAPassEndsBesideEditsAfterABatchThatWasStopped|TestALastBatch.*|TestAPassTooSlowAtEachSizeHalvesUntilItEnds|TestAPassEndsBesideA.*)$'
part stop -count=5 -tags testhooks -timeout 20m -run "$N" $D/docs
part batches -count=1 -tags testhooks -timeout 30m -run 'Batch|Plan' $D/refs
go vet -tags testhooks $D/refs $D/docs; echo "=== vet exit $? $(date +%T)"
cp internal/dispatch/refs/block_batch.go /tmp/keep.go
sed -i 's@case batch.Alone && !(batch.Edited && few) ||@case batch.Alone ||@' internal/dispatch/refs/block_batch.go; git diff --stat
part control -count=2 -tags testhooks -timeout 20m -run '^TestAPassEndsBesideEditsAfterABatchThatWasStopped$' $D/docs
cp /tmp/keep.go internal/dispatch/refs/block_batch.go; git diff --stat
part docs -count=1 -tags testhooks -timeout 60m $D/docs
echo "=== all ran $(date +%T), rc $rc"; exit $rc
