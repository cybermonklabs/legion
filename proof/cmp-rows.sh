# Runs inside the Job: the timed rows at three commits on one machine, forward and back.
set -u
echo "$DIAG" | base64 -d | gzip -d > /tmp/diag.py; grep -m1 'model name' /proc/cpuinfo; rc=0
export LOCK_HOLDS_COPIES=1 LOCK_HOLDS_REPEAT=1 LOCK_HOLDS_BATCH=2000 LOCK_HOLDS_X=1
build() {
	git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$2" && git checkout -qf "$2" || exit 1
	(cd packages/envoy && python3 /tmp/diag.py && go test -c -tags testhooks -o "/tmp/$1.test" ./internal/dispatch/docs) || { echo "BUILD FAILED $1"; exit 1; }
	mkdir -p "/tmp/src-$1" && git archive "$2" packages/envoy/internal/dispatch/docs | tar -x -C "/tmp/src-$1"; echo "=== built $1 at $2 $(date +%T)"
}
build before "$NB"; build after "$HB"
turn=0
for k in before after after before before after; do
	turn=$((turn+1)); echo "=== run $turn $k $(date +%T)"
	(cd packages/envoy/internal/dispatch/docs && LOCK_HOLDS_ROWS="$ROWS" timeout 25m "/tmp/$k.test" -test.count=1 -test.v -test.timeout 24m -test.run '^TestMeasureLockHolds$') > "/tmp/$turn-$k.out" 2>&1
	echo "=== run $turn $k exit $? $(date +%T)"
	grep -E '^LOCK (DIAG|TOTAL|ORDER|RESULT|WRITER|ROW)|stopped step=|faults|^ *(it |[0-9a-zA-Z]+ run)|panic|FAIL|--- ' "/tmp/$turn-$k.out" | cut -c1-6000 | sed "s/^/$turn $k| /"
done
