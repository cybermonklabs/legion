#!/usr/bin/env bash
# run.sh STAGE...: the stages are go-red go go-bus go-mutants ts-red ts-green ts ts-mutants.
# It runs in the checkout that REPO names, or that holds this directory. go-red puts the change back
# after its run. ts-green applies the TypeScript change, which ts and ts-mutants need.
P=$(dirname "$(readlink -f "$0")")
export REPO=${REPO:-$(git -C "$P" rev-parse --show-toplevel)}
GO="$REPO/packages/envoy"
NEW='TestATradeWithoutThePath|TestReplacedSessions|TestOnlyTheNewestSixteen|TestAPlaceholderTradeNames|TestATokenToTryAgain|TestTheRenewalLoopAsks|TestTheRenewalLoopTakes|TestATokenFileHandsOn|TestAnAnswerWhosePath|TestTheWireCorpus|TestASessionAsksFor|TestARefusedFirst|TestARefusedTokenToTry|TestAnAskThatFailed|TestAnAdmissionEnds|TestTheSessionKeeperMovesNo'
BUS='^(TestAClientWithNoSeedConnectsToAServerWithoutAuthorization|TestAClientWithItsSeedConnectsToAServerThatRequiresIt|TestAClientWithNoSeedIsRefusedByAServerThatRequiresOne|TestAGivenCredentialIsPresentedAndNoCredentialVariableIsRead|TestARefusedCredentialIsLoggedOnceAMinuteAndRetried|TestAFailedReconnectAttemptLogsOneWarnAMinute|TestDialInTheBackgroundRelaysACoreSubscriptionMadeBeforeItConnects|TestAConnectThatFailsEveryTryWaitsAfterItsLastAsBefore|TestTheRetryAfterAFailedFirstDialWaitsOnTheDialClock|TestAReplacementDialWaitsBetweenItsTriesOnTheDialClock)$'
rc=0
did() { echo "## $1 rc=$2"; [ "$2" = "$3" ] || rc=1; }
for stage in "$@"; do
	echo "## $stage begins"
	case $stage in
	go-red)
		git -C "$REPO" apply "$P/go-red.patch" || exit 2
		go -C "$GO" test -count=1 -timeout 400s -run "$NEW" ./internal/cipherclient ./natscred; r=$?
		git -C "$REPO" apply -R "$P/go-red.patch" || exit 2
		did "$stage" $r 1 ;;
	go) go -C "$GO" test -count=1 -timeout 600s ./internal/cipherclient ./natscred; did "$stage" $? 0 ;;
	go-bus) go -C "$GO" test -count=1 -timeout 300s -v -run "$BUS" ./internal/bus; did "$stage" $? 0 ;;
	go-mutants)
		python3 "$P/mutants.py" > "$P/mutants.tsv" || exit 2
		while IFS=$'\t' read -r name pkg run; do
			go -C "$GO" test -count=1 -timeout 170s -overlay "$P/mutants/$name.json" -run "$run" "$pkg" > "$P/mutants/$name.txt" 2>&1 < /dev/null
			did "mutant $name" $? 1
			grep -E "^\s*--- FAIL|build failed|^panic|\.go:[0-9]+:[0-9]+:" "$P/mutants/$name.txt" | head -8
		done < "$P/mutants.tsv" ;;
	ts-red) (cd "$REPO/packages/cipher-client" && bun test --timeout 20000 --preload @legion/test-fixtures/row-deadline src/__tests__/mail-path.test.ts src/__tests__/wire.test.ts); did "$stage cipher-client" $? 1
		(cd "$REPO/packages/envoy-client" && bun test --timeout 20000 src/__tests__/nats-credential-keeper.test.ts src/__tests__/nats-dial-retry.test.ts); did "$stage envoy-client" $? 1 ;;
	ts-green) git -C "$REPO" apply "$P/ts-green.patch" || exit 2 ;;
	ts) for p in cipher-client envoy-client; do
			(cd "$REPO/packages/$p" && bun run typecheck); did "$p typecheck" $? 0
			(cd "$REPO" && bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/$p/); did "$p biome" $? 0
		done
		(cd "$REPO/packages/cipher-client" && bun run test); did "cipher-client tests" $? 0
		(cd "$REPO/packages/envoy-client" && bun test --timeout 20000 src/__tests__/nats-*.test.ts src/__tests__/broker-credential*.test.ts src/__tests__/credential-*.test.ts); did "envoy-client tests" $? 0 ;;
	ts-mutants) python3 "$P/tsmutants.py" ;;
	*) echo "no stage $stage"; exit 2 ;;
	esac
done
exit $rc
