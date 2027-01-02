# Runs inside the Job: the change's own tests at the head, one group at a time, each result printed as it comes.
set -u
cd "$(git rev-parse --show-toplevel)/packages/envoy"; echo "=== head $(git rev-parse HEAD) $(date +%T)"
go test -c -tags testhooks -o /tmp/docs.test ./internal/dispatch/docs || { echo '=== BUILD FAILED'; exit 1; }
echo "=== built $(date +%T)"; cd internal/dispatch/docs
group() { # name timeout pattern
	timeout "$(( $2 + 1 ))m" /tmp/docs.test -test.v -test.count=1 -test.timeout "$2m" -test.run "$3" 2>&1 | tee "/tmp/$1.out" | grep --line-buffered -E '^(--- |panic: |ok|FAIL|PASS)|^	panic|running tests:|^	*Test[A-Za-z0-9_/]+ \('
	echo "=== $1 exit ${PIPESTATUS[0]} $(date +%T): $(grep -cE '^--- PASS' "/tmp/$1.out") pass, $(grep -cE '^--- FAIL' "/tmp/$1.out") fail"
	grep -E '_test\.go:[0-9]+: ' "/tmp/$1.out" | grep -vE 'storetest:|cloned from' | head -12 | cut -c1-400
}
group rewritten 4 '^(TestTheObjectPassStaysOwedWhileAnOwnerIsHeld|TestTheEventCursorWaitsForACommentWhoseOwnerIsHeld)$'
group background 12 "^($(git show HEAD:packages/envoy/internal/dispatch/docs/background_lock_test.go HEAD:packages/envoy/internal/dispatch/docs/block_index_version_text_test.go HEAD:packages/envoy/internal/dispatch/docs/index_steps_wait_test.go HEAD:packages/envoy/internal/dispatch/docs/room_lock_wait_test.go | grep -oE '^func Test[A-Za-z0-9_]+' | sed 's/^func //' | paste -sd'|'))\$"
group pass 12 'Object|Orphan|EventCursor|EventLog|StaleLens|EventsAfter'
group lines 15 'TestAnIssueCloseIsReread|OwnerLock|StoreWriter|Excerpt'
