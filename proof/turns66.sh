set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "=== head $(git rev-parse HEAD) $(date +%T)"
cd packages/envoy; D=./internal/dispatch; S=$D/store
part() { local name=$1; shift; echo "=== $name $(date +%T)"; go test -json -count=1 "$@" > "/tmp/$name.json" 2>&1; code=$?; echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1; }
part turns -tags testhooks -timeout 30m -run 'Turn|Background|Hold|Lock|Write|Step|Order|Registry|Migration' $S
part advisory -tags testhooks -timeout 20m $S/advisorystore
part storetest -tags testhooks -timeout 20m $S/storetest/...
part outside -tags testhooks -timeout 20m -run 'Lock|Advisory|Registry|Outside|Census' $D/docs $D/refs $D/graphstore $D/graphcensus
echo "=== all ran $(date +%T), rc $rc"; exit $rc
