# Runs inside the Job: the boot repair's test 20 times, then its package, at each commit in turn.
set -u
T='^TestTheBootRepairReopensOnceTheTreeIsFree$'; P=./internal/dispatch/api/tests/dependencies
for c in $COMMITS; do
	git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$c" && git checkout -qf "$c" || { echo "=== $c not fetched"; continue; }
	cd packages/envoy; go test -c -tags testhooks -o /tmp/dep.test $P || { echo "=== $c BUILD FAILED"; cd ../..; continue; }
	(cd $P && /tmp/dep.test -test.v -test.count=20 -test.timeout 15m -test.run "$T") > /tmp/out 2>&1; code=$?
	echo "=== $c alone exit $code $(date +%T): $(grep -cE '^--- PASS' /tmp/out) pass, $(grep -cE '^--- FAIL' /tmp/out) fail"
	grep -E '^--- ' /tmp/out | sed 's/.*(//' | paste -sd' '; grep -E '_test\.go:[0-9]+: ' /tmp/out | grep -v 'cloned from' | sed 's/^ *//' | sort | uniq -c | sort -rn | head -14 | cut -c1-260
	(cd $P && /tmp/dep.test -test.v -test.count=2 -test.timeout 20m) > /tmp/out 2>&1; code=$?
	echo "=== $c package twice exit $code $(date +%T): $(grep -cE '^--- PASS' /tmp/out) pass, $(grep -cE '^--- FAIL' /tmp/out) fail"; grep -E '^--- FAIL' /tmp/out
	cd ../..
done
echo "=== all groups ran $(date +%T)"
