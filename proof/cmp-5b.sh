# Runs inside the Job: row 5b at main and at the change on one machine, forward and back.
set -u
grep -m1 'model name' /proc/cpuinfo; rc=0
grep -q 8481C /proc/cpuinfo || { echo 'NOT THE MACHINE'; exit 3; }
mkdir -p /work/out
export LOCK_HOLDS_COPIES=1 LOCK_HOLDS_REPEAT=1 LOCK_HOLDS_ROWS=5b
build() {
	git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$2" && git checkout -qf "$2" || exit 1
	(cd packages/envoy && go test -c -tags testhooks -o "/tmp/$1.test" ./internal/dispatch/docs) || { echo "BUILD FAILED $1"; exit 1; }
	echo "=== built $1 at $2 $(date +%T)"
}
build main "$NB"; build change "$HB"
turn=0
for k in main change change main main change; do
	turn=$((turn+1)); echo "=== run $turn $k $(date +%T)"
	(cd packages/envoy/internal/dispatch/docs && timeout 25m "/tmp/$k.test" -test.count=1 -test.v -test.timeout 24m -test.run '^TestMeasureLockHolds$') > "/tmp/$turn-$k.out" 2>&1
	echo "=== run $turn $k exit $? $(date +%T)"
	grep -E 'LOCK (ROW|HOLD|PART|WRITER|PROCESSOR|DISK)|panic|FAIL|--- |_test\.go:' "/tmp/$turn-$k.out" | cut -c1-420 | sed "s/^/$turn $k| /"
done
