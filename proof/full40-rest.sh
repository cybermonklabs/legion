set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "=== head $(git rev-parse HEAD) $(date +%T)"
cd packages/envoy; D=./internal/dispatch; T=$D/api/tests
part() { # name [go test arguments...]
	local name=$1; shift; echo "=== $name $(date +%T)"
	go test -json -count=1 "$@" > "/tmp/$name.json" 2>&1; code=$?
	echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1
}
run() { # name command... : a command whose output matters only where it fails
	local name=$1; shift; "$@" > "/tmp/$name.out" 2>&1; code=$?; echo "=== $name exit $code $(date +%T)"; [[ $code == 0 ]] || { rc=1; tail -40 "/tmp/$name.out" | cut -c1-300; }
}
for p in $D/refs $D/store $D/graphcensus; do part "$(basename $p)" -tags testhooks -timeout 60m $p; done
part cmd-dispatch -tags 'testhooks multiprocess' -timeout 60m ./cmd/dispatch
echo "=== all groups ran $(date +%T), rc $rc"; exit $rc
