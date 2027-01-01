#!/usr/bin/env bash
# people-replies-tester.sh BASE: the changed tests, two faults, then the tester's three cases on this tree beside the listener of BASE
set -uo pipefail
bad=0; here=$PWD; M=$1
show='^ *(--- |ok|FAIL|PASS|panic)|SEEN \||UNMET \||UNKNOWN|_test.go:[0-9]+|DATA RACE|\.go:[0-9]+:[0-9]+:'
if [ "${2:-}" != tester ]; then
(cd packages/envoy && go vet ./cmd/listener/ && go vet -tags testhooks ./cmd/listener/) || exit 1
(cd packages/envoy && go test -count=4 -timeout 280s -run 'TestADurableKeptAtAnAddress|TestAListenerThatCannotHear' ./cmd/listener/) 2>&1 | grep -E "$show" | cut -c1-520 | head -60
[ "${PIPESTATUS[0]}" = 0 ] || exit 1
(cd packages/envoy && go test -race -count=1 -timeout 280s -run 'TestADurable(KeptAt|At)AnAddress|TestAListenerThatCannotHear|TestAWildcardSubscriberLeaves|TestAMoveTheGrantRefuses' ./cmd/listener/) 2>&1 | grep -E "$show" | cut -c1-520 | head -60
[ "${PIPESTATUS[0]}" = 0 ] || exit 1
bash wipcheck/why.sh nats-listener-unheard-address-taken nats-listener-copy-of-a-move-handled 2>&1 | cut -c1-600 | tail -n 12
[ "${PIPESTATUS[0]}" = 0 ] || bad=1
fi
B=$(mktemp -d)
git cat-file -e "$M^{commit}" 2>/dev/null || git fetch -q --depth 1 origin "$M"
git worktree add -q --detach "$B/main" "$M" || exit 3
go -C "$B/main/packages/envoy" build -o "$B/older-listener" ./cmd/listener || exit 3
go -C packages/envoy build -o "$B/this-listener" ./cmd/listener || exit 3
export OLDER_LISTENER=$B/older-listener THIS_LISTENER=$B/this-listener
for part in findings replies; do cp "wipcheck/people-tester-$part.sh" "packages/envoy/cmd/listener/tester_${part}_live_test.go" || exit 3; done
for test in TestTesterAListenerWithItsOwnAccountBesideAWatcher TestTesterAWatcherOfEverythingLeavesLater TestTesterTheLongestSubjectIsStored; do
	(cd packages/envoy && go test -count=1 -tags testhooks -timeout 40m -v -run "$test\$" ./cmd/listener/) >"$B/$test.log" 2>&1; status=$?
	echo "== $test exit $status"; grep -aE "$show" "$B/$test.log" | sed 's/^ *tester_[a-z_]*.go:[0-9]*: //' | cut -c1-420 | head -50
	[ "$status" = 0 ] && ! grep -q "no tests to run" "$B/$test.log" || bad=1
done
rm -f "$here"/packages/envoy/cmd/listener/tester_*_live_test.go
echo "COMPLETE bad=$bad"; exit "$bad"
