# Runs inside the Job: does the change compile and pass its own tests merged with the main that holds #17872?
set -u
cd "$(git rev-parse --show-toplevel)"
git fetch -q --depth 3 https://github.com/cybermonklabs/legion refs/pull/16330/merge && git checkout -qf FETCH_HEAD || { echo '=== merge not fetched'; exit 1; }
git log -1 --format='=== merge %H of %P'; git fetch -q --depth 400 https://github.com/cybermonklabs/legion "$(git rev-parse HEAD^1)"
git merge-base --is-ancestor 48a8a6bcfb6d33dd101b9923751b88ab89290345 HEAD^1 && echo '=== holds 17872' || echo '=== 17872 is not in the history that was fetched'
ls packages/envoy/go.mod > /dev/null || exit 1; cd packages/envoy
go vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch > /tmp/vet 2>&1; echo "=== vet with testhooks exit $?"; grep -E '\.go:[0-9]+' /tmp/vet | head -20 | cut -c1-300
go build ./internal/dispatch/... ./cmd/dispatch > /tmp/build 2>&1; echo "=== build without testhooks exit $?"; grep -E '\.go:[0-9]+' /tmp/build | head -20 | cut -c1-300
go test -tags testhooks -count=1 -v -timeout 20m -run 'TestAPassIndexesTheTextOfAVersion|TestAPassKeepsTheRowsOfAVersion|TestABlockWhoseWordsNothingElseHolds|TestEachIndexStepWaits|CloseOfADeletedRoom|UnlockedRoomCloses|LastBatchIsNotStopped|StepThatEnds|ThreeEnds|OnlyACompleteIndex|ListedBlocks|BackgroundLock|TestAnIssueCloseIsReread|OwnerLock' ./internal/dispatch/docs > /tmp/out 2>&1; echo "=== docs exit $?: $(grep -cE '^--- PASS' /tmp/out) pass, $(grep -cE '^--- FAIL' /tmp/out) fail"; grep -E '^--- FAIL' /tmp/out | head
go test -tags testhooks -count=1 -v -timeout 10m -run '^(TestAStep.*|TestTheLast.*|TestABackground.*)$' ./internal/dispatch/store > /tmp/out 2>&1; echo "=== steps exit $?: $(grep -cE '^--- PASS' /tmp/out) pass, $(grep -cE '^--- FAIL' /tmp/out) fail"; grep -E '^--- FAIL' /tmp/out | head
go test -tags testhooks -count=1 -v -timeout 10m -run '^(TestAWriterMentionsAnIssueThatTheyDoNotSee|TestAWriterRecordsADecisionByNodesThatTheyDoNotSee)$' ./internal/dispatch/refs > /tmp/out 2>&1; echo "=== hidden exit $?: $(grep -cE '^--- PASS' /tmp/out) pass, $(grep -cE '^--- FAIL' /tmp/out) fail"
