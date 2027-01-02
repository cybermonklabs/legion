set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "=== head $(git rev-parse HEAD) $(date +%T)"
cd packages/envoy; D=./internal/dispatch; S=$D/store
run() { local name=$1; shift; "$@" > "/tmp/$name.out" 2>&1; code=$?; echo "=== $name exit $code $(date +%T)"; [[ $code == 0 ]] || { rc=1; grep -vE '^ok|no test files' "/tmp/$name.out" | head -40 | cut -c1-300; }; }
part() { local name=$1; shift; echo "=== $name $(date +%T)"; go test -json -count=1 "$@" > "/tmp/$name.json" 2>&1; code=$?; echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1; }
run vet-tagged go vet -tags testhooks $D/... ./cmd/...
run vet-untagged go vet $D/... ./cmd/dispatch/...
run turns go test -count=1 -tags testhooks -timeout 30m -run 'Turn|Background|Hold|Lock|Meaning|Registry|Migration' $S
run census-of-locks go test -count=1 -tags testhooks -timeout 20m -run 'Lock|Advisory|Registry|Outside|Census' $D/storetest/... $D/store/... $D/docs $D/refs $D/graphstore $D/graphcensus
part refs -tags testhooks -timeout 30m $D/refs; part graphcensus -tags testhooks -timeout 30m $D/graphcensus
echo "=== all ran $(date +%T), rc $rc"; exit $rc
