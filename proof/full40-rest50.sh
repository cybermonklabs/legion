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
run vet-tagged go vet -tags 'testhooks multiprocess' $D/... ./cmd/dispatch
run vet-untagged go vet $D/... ./cmd/dispatch
run build-docs-tagged go test -c -tags testhooks -o /tmp/docs.test $D/docs
run build-docs-untagged go test -c -o /tmp/docs0.test $D/docs
part untagged -timeout 10m -run '^(TestARolledBackWriteIsNoAuthorOfTheNextVersion|TestFailedLiveWritesReloadTheDurableDocument|TestTheCompactionSweepFoldsADocumentTheRestartedServiceNeverOpened)$' $D/docs
part closes-five-times -tags testhooks -timeout 30m -count=5 -run 'TestAnIssueCloseIsReread|CloseOfADeletedRoom|UnlockedRoomCloses|TestTwoObjectPassesAtOnce|OnlyTheThirdStopInARow' $D/docs
part graphcensus -tags testhooks -timeout 60m $D/graphcensus
part cmd-hangs -tags 'testhooks multiprocess' -timeout 6m -run '^TestGitHubCountsServerRefusesTheCoveredRepositoriesToAPerson$' ./cmd/dispatch
part cmd-dispatch -tags 'testhooks multiprocess' -timeout 90m -skip '^TestGitHubCountsServerRefusesTheCoveredRepositoriesToAPerson$' ./cmd/dispatch
echo "=== all groups ran $(date +%T), rc $rc"; exit $rc
