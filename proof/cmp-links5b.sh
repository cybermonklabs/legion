# Runs inside the Job: row 5b's case of links with production's row counts, at main and at the change on one machine, forward and back.
set -u
grep -m1 'model name' /proc/cpuinfo; grep -q 8481C /proc/cpuinfo || { echo 'NOT THE MACHINE'; exit 3; }
echo "$DIAG" | base64 -d | gzip -d > /tmp/links5b.py
export LOCK_HOLDS_COPIES=1000 LOCK_HOLDS_REPEAT=3 LOCK_HOLDS_ROWS=5b
build() {
	git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$2" && git checkout -qf "$2" || exit 1
	(cd packages/envoy && python3 -I /tmp/links5b.py && go test -c -tags testhooks -o "/tmp/$1.test" ./internal/dispatch/docs) || { echo "BUILD FAILED $1"; exit 1; }
	git checkout -qf . ; echo "=== built $1 at $2 $(date +%T)"
}
build main "$NB"; build change "$HB"
turn=0
for k in main change change main; do
	turn=$((turn+1)); echo "=== run $turn $k $(date +%T)"
	(cd packages/envoy/internal/dispatch/docs && timeout 60m "/tmp/$k.test" -test.count=1 -test.v -test.timeout 59m -test.run '^TestMeasureLockHolds$') > "/tmp/$turn-$k.out" 2>&1
	echo "=== run $turn $k exit $? $(date +%T)"
	grep -E 'LOCK (ROW|HOLD|PART|SPENT|LINKS|PROCESSOR|DISK)|LOCK FILL graph_tuples with|panic|^ *--- |_test\.go:[0-9]+: ' "/tmp/$turn-$k.out" | grep -v 'cloned from' | cut -c1-420 | sed "s/^/$turn $k| /"
done
