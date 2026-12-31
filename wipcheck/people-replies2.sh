#!/usr/bin/env bash
# people-replies2.sh: vets of the changed packages, the new and changed tests, and the faults of the review's fixes
cd packages/envoy || exit 1
failed=0
run() {
	echo "=== $*"
	"$@" 2>&1 | grep -vE '^(=== (RUN|PAUSE|CONT)|\{"time)' | cut -c1-600 | tail -n 160
	local status=${PIPESTATUS[0]}
	echo "=== exit $status"
	[ "$status" = 0 ] || failed=1
}
run go vet ./internal/bus/... ./cmd/listener/ ./cmd/dispatch/ ./internal/webhook/ ./natsgrant/
run go test -count=1 -timeout 280s -run 'TestADurable(KeptAt|At)AnAddressWithoutItsStoresWord|TestAWildcardSubscriberLeaves|TestAnAddressOnlyDurableCorrection' -v ./cmd/listener/
run go test -count=1 -timeout 280s -run 'TestAPublishTakesItsAnswer|TestAReaderIsRefused|TestAConnectWhoseGrant|TestEachSendIsCapped|TestStartRequestStored' ./internal/bus/
run go test -count=1 -timeout 280s -run 'TestGitHubHandlerStoresAPushWhoseRef' ./internal/webhook/
run go test -count=1 -timeout 280s -run 'TestAListenerHearsTheAnswer' ./natsgrant/
cd ../..
[ "$failed" = 0 ] || { echo "STOPPED BEFORE THE FAULTS"; exit 1; }
[ $# = 0 ] || run bash wipcheck/why.sh "$@"
echo "=== all: $failed"
exit "$failed"
