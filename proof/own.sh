# Runs inside the Job: this change's own tests by name, then the new index tests over the old pass.
set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "head $(git rev-parse HEAD)"; grep -m1 'model name' /proc/cpuinfo
cd packages/envoy; D=./internal/dispatch
part() { # name [go test arguments...]
	local name=$1; shift; echo "=== $name $(date +%T)"
	go test -json -count=1 "$@" > "/tmp/$name.json" 2>&1; code=$?
	echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1
}
echo "=== build $(date +%T)"; go vet -tags testhooks $D/store/... $D/docs $D/refs $D/graphcensus $D/api/core $D/api $D/api/tests/checks && echo "vet passed" || rc=1
part store -tags testhooks -timeout 20m -run 'Step|Hold|Ends|Turn|Background' $D/store
part graphcensus -tags testhooks -timeout 20m $D/graphcensus
part refs -tags testhooks -timeout 20m $D/refs
part docs-own -tags testhooks -timeout 30m -run "$DOCS" $D/docs
part checks -tags testhooks -timeout 20m -run 'Part|Settle|Limit' $D/api/tests/checks
echo "=== control: the new index tests over the old pass"
git show "$OLDPASS:packages/envoy/internal/dispatch/docs/block_index_pass.go" > internal/dispatch/docs/block_index_pass.go
python3 - <<'PY'
import re
p='internal/dispatch/docs/block_index_pass.go'; s=open(p).read(); print('readStoredVersion' in s)
PY
part control -tags testhooks -timeout 20m -run "$NEWTESTS" $D/docs
exit $rc
