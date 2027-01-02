# trial3.sh <directory with one.sql> <name of the baseline> <trial head> : pins for that baseline, then the three commits beside it (beside3, delete3, oldguard3)
set -euo pipefail; H=$TMPDIR/tester10598; A=$1; N=$2; S=$3; M=packages/envoy/internal/dispatch/store/migrations; P=packages/envoy/internal/dispatch/store/cmd/baseline/history_pins.json
X=$H/pinsdir; rm -rf $X; mkdir -p $X/set $X/made/$M $X/made/$(dirname $P); git -C $H/head archive $S $M | tar -x -C $X/set; cp $A/one.sql $X/set/$M/$N; cp $A/one.sql $X/made/$M/$N
cp $H/zz_pins_test.go $H/round1/packages/envoy/internal/dispatch/store/cmd/baseline/
( cd $H/round1/packages/envoy && ZZ_REPO=$H/head ZZ_MIGRATIONS=$X/set/$M ZZ_OUT=$X/made/$P GOMAXPROCS=3 DISPATCH_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:55671/postgres?sslmode=disable' go test -tags testhooks -count=1 ./internal/dispatch/store/cmd/baseline -run '^TestZZPins$' )
cat $X/made/$P; tar -C $X/made -cf $A/made.tar packages; bash $H/beside3.sh $A $S 2>&1 | tail -3; rm -rf $X
