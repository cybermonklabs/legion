# Runs inside the Job: vet and the tests that the last head reaches, one group at a time, each result printed as it comes.
set -u
cd "$(git rev-parse --show-toplevel)/packages/envoy"; echo "=== head $(git rev-parse HEAD) $(date +%T)"
go vet -tags 'testhooks multiprocess' ./internal/dispatch/... ./cmd/dispatch > /tmp/vet 2>&1; echo "=== vet with testhooks exit $?"; grep -E '\.go:[0-9]+' /tmp/vet | head -20 | cut -c1-300
go build ./internal/dispatch/... ./cmd/dispatch > /tmp/build 2>&1; echo "=== build without testhooks exit $?"; grep -E '\.go:[0-9]+' /tmp/build | head -20 | cut -c1-300
go test -c -tags testhooks -o /tmp/docs.test ./internal/dispatch/docs || { echo '=== BUILD FAILED'; exit 1; }
go vet ./internal/dispatch/... ./cmd/dispatch > /tmp/vet0 2>&1; echo "=== vet without testhooks exit $?"; grep -E '\.go:[0-9]+' /tmp/vet0 | head -20 | cut -c1-300
go test -count=1 -v -timeout 5m -run '^(TestARolledBackWriteIsNoAuthorOfTheNextVersion|TestFailedLiveWritesReloadTheDurableDocument|TestTheCompactionSweepFoldsADocumentTheRestartedServiceNeverOpened)$' ./internal/dispatch/docs > /tmp/untagged.out 2>&1; echo "=== untagged exit $?: $(grep -cE '^--- PASS' /tmp/untagged.out) pass, $(grep -cE '^--- FAIL' /tmp/untagged.out) fail"
echo "=== built $(date +%T)"; cd internal/dispatch/docs
group() { # name timeout pattern count
	timeout "$(( $2 + 1 ))m" /tmp/docs.test -test.v -test.count="${4:-1}" -test.timeout "$2m" -test.run "$3" 2>&1 | tee "/tmp/$1.out" | grep --line-buffered -E '^(--- |panic: |ok|FAIL|PASS)|^	panic|running tests:|^	*Test[A-Za-z0-9_/]+ \('
	echo "=== $1 exit ${PIPESTATUS[0]} $(date +%T): $(grep -cE '^--- PASS' "/tmp/$1.out") pass, $(grep -cE '^--- FAIL' "/tmp/$1.out") fail"
	grep -E '_test\.go:[0-9]+: ' "/tmp/$1.out" | grep -vE 'storetest:|cloned from' | head -12 | cut -c1-400
}
group gauge 4 '^TestOnlyTheThirdStopInARowOfASettlementSetsTheTimeThatTheAlertReads$' 5
group rewritten 4 '^(TestTheObjectPassStaysOwedWhileAnOwnerIsHeld|TestTheEventCursorWaitsForACommentWhoseOwnerIsHeld)$'
group background 12 "^($(git show HEAD:packages/envoy/internal/dispatch/docs/background_lock_test.go HEAD:packages/envoy/internal/dispatch/docs/block_index_version_text_test.go HEAD:packages/envoy/internal/dispatch/docs/index_steps_wait_test.go HEAD:packages/envoy/internal/dispatch/docs/room_lock_wait_test.go | grep -oE '^func Test[A-Za-z0-9_]+' | sed 's/^func //' | paste -sd'|'))\$"
group twopass 8 '^TestTwoObjectPassesAtOnceStateANodeAsOnePassDoes$' 10
group pass 12 'Object|Orphan|EventCursor|EventLog|StaleLens|EventsAfter'
group lines 15 'TestAnIssueCloseIsReread|OwnerLock|StoreWriter|Excerpt'
group settlement 15 'Settlement|Settles'
cd "$(git rev-parse --show-toplevel)/packages/envoy"
other() { # name package pattern
	go test -tags testhooks -count=1 -v -timeout 10m -run "$3" "./internal/dispatch/$2" > "/tmp/$1.out" 2>&1; echo "=== $1 exit $? $(date +%T): $(grep -cE '^--- PASS' "/tmp/$1.out") pass, $(grep -cE '^--- FAIL' "/tmp/$1.out") fail"; grep -E '^--- FAIL|_test\.go:[0-9]+: ' "/tmp/$1.out" | grep -vE 'storetest:|cloned from' | head -12 | cut -c1-400
}
other steps store '^(TestAStep.*|TestTheLast.*|TestABackground.*)$'
other hidden refs '^(TestAWriterMentionsAnIssueThatTheyDoNotSee|TestAWriterRecordsADecisionByNodesThatTheyDoNotSee)$'
# The control: without the call in noteStop, the gauge's test must fail.
sed -i '/NoteStopped(settlementStep, stops)/d' internal/dispatch/docs/settlement_limit.go; git diff --stat | cat
go test -tags testhooks -count=1 -v -timeout 5m -run '^TestOnlyTheThirdStopInARowOfASettlementSetsTheTimeThatTheAlertReads$' ./internal/dispatch/docs > /tmp/control.out 2>&1; echo "=== control exit $? (must be 1): $(grep -cE '^--- PASS' /tmp/control.out) pass, $(grep -cE '^--- FAIL' /tmp/control.out) fail"; grep -E 'settlement_limit_test\.go:[0-9]+|background_lock_test\.go:[0-9]+|build failed' /tmp/control.out | head -5 | cut -c1-300
echo "=== all groups ran $(date +%T)"
