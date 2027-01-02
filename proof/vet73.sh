set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "=== head $(git rev-parse HEAD) $(date +%T)"
cd packages/envoy; D=./internal/dispatch
run() { local name=$1; shift; "$@" > "/tmp/$name.out" 2>&1; code=$?; echo "=== $name exit $code $(date +%T)"; [[ $code == 0 ]] || { rc=1; grep -vE '^ok|no test files|^go: ' "/tmp/$name.out" | head -60 | cut -c1-300; }; }
part() { local name=$1; shift; echo "=== $name $(date +%T)"; go test -json -count=1 "$@" > "/tmp/$name.json" 2>&1; code=$?; echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1; }
part excerpts -tags testhooks -timeout 20m -run 'Excerpt|Marking|Repair|Stale' $D/refs
run vet-tagged go vet -tags testhooks $D/... ./cmd/...
run vet-untagged go vet $D/... ./cmd/dispatch/...
part refs -tags testhooks -timeout 30m $D/refs
part excerpt-readers -tags testhooks -timeout 30m -run 'Excerpt|TwoBuild' $D/docs $D/api/tests/graph $D/api/tests/search ./cmd/dispatch
echo "=== all ran $(date +%T), rc $rc"; exit $rc
