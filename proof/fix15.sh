# Runs inside the Job: the vet, the tests that failed or did not run at C12 with their logs, then the control.
set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "head $(git rev-parse HEAD)"; grep -m1 'model name' /proc/cpuinfo
cd packages/envoy; D=./internal/dispatch
echo "=== price $(date +%T)"; go test -v -count=1 -tags testhooks -timeout 10m -run 'TestABlockWhoseWordsNothingElseHolds' $D/docs 2>&1 | grep -vE 'built an index|building a search|built a search|retired index|INFO dispatch: (committed|built|building)' | cut -c1-1500 | tail -80; [[ ${PIPESTATUS[0]} == 0 ]] || rc=1
echo "=== vet $(date +%T)"; go vet -tags testhooks $D/... 2>&1 | tail -60; [[ ${PIPESTATUS[0]} == 0 ]] && echo "vet passed $(date +%T)" || rc=1
part() { # name [go test arguments...]
	local name=$1; shift; echo "=== $name $(date +%T)"
	go test -json -count=1 "$@" > "/tmp/$name.json" 2>&1; code=$?
	echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1
}
part docs-own -tags testhooks -timeout 30m -run "$DOCS" $D/docs
part graphcensus -tags testhooks -timeout 20m $D/graphcensus
part refs -tags testhooks -timeout 30m $D/refs
part cmd -timeout 40m -tags 'testhooks multiprocess' -run '^(TestTheServerAnswersOnlyAfterTheParentStatusRepair|TestAStopDuringParentStatusRepairExitsCleanly|TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled)$' ./cmd/dispatch
echo "=== control: no index from the version's own text"
python3 - <<'PY'
p='internal/dispatch/docs/block_index_pass.go'; s=open(p).read(); a='if pass.text == textAhead && !settles {'
assert s.count(a)==1; open(p,'w').write(s.replace(a,'if false && pass.text == textAhead && !settles {'))
PY
part control -tags testhooks -timeout 20m -run "$NEWTESTS" $D/docs
exit $rc
