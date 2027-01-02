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
NEW='^(TestAPassNamesOnlyTheLinksWithoutANode|TestNamedLinkWritesBoundWorkUnderMisleadingTargetStatistics|TestThousandsOfLinksAreWrittenFromFewRowsEach|TestADocumentsStatementsPassNoRowsOfOthersWithoutStatistics)$'
run vet go vet -tags testhooks $D/refs $D/docs
part named -tags testhooks -timeout 30m -run "$NEW" $D/refs
control() { # name sed-expression
	sed -i "$2" $D/refs/block_nodes.go; git diff --stat; go test -count=1 -tags testhooks -timeout 10m -run '^TestAPassNamesOnlyTheLinksWithoutANode$' $D/refs > "/tmp/$1.out" 2>&1; echo "=== control $1 exit $? (must be 1) $(date +%T)"
	grep -E '_test.go:|^(---|ok|FAIL)|^#|block_nodes.go:' "/tmp/$1.out" | cut -c1-260; git checkout -qf .
}
control every-pair 's/^\tif len(b.nameless) == 0 {$/\tif b.nameless = b.pairs; len(b.nameless) == 0 {/'
control none 's/^\t\tb.nameless = append(b.nameless, pair)$//'
part refs -tags testhooks -timeout 60m $D/refs
part docs -tags testhooks -timeout 90m $D/docs
part api-documents -tags testhooks -timeout 60m $T/documents $T/artifacts $T/asks
echo "=== all groups ran $(date +%T), rc $rc"; exit $rc
