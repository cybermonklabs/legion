set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "=== head $(git rev-parse HEAD) $(date +%T)"
cd packages/envoy; D=./internal/dispatch; S=$D/store
run() { local name=$1; shift; "$@" > "/tmp/$name.out" 2>&1; code=$?; echo "=== $name exit $code $(date +%T)"; [[ $code == 0 ]] || { rc=1; grep -vE '^ok|no test files' "/tmp/$name.out" | head -40 | cut -c1-300; }; }
part() { local name=$1; shift; echo "=== $name $(date +%T)"; go test -json -count=1 "$@" > "/tmp/$name.json" 2>&1; code=$?; echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1; }
run vet-tagged go vet -tags testhooks $D/... ./cmd/...
run vet-untagged go vet $D/... ./cmd/dispatch/...
part refs -tags testhooks -timeout 30m $D/refs
part graphstore -tags testhooks -timeout 30m $D/graphstore
part block-index -tags testhooks -timeout 40m -run 'Block|Batch|Pass|Index|Lock|Step|Settle|Window|Excerpt|Link' $D/docs
echo "=== all ran $(date +%T), rc $rc"; exit $rc
