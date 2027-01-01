#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestTheConfiguredSourceJudgesBothLoginStoresAndCountsAChangedList|TestASignInAtTheHubTakesOneTripForEachStatementToTheLoginsDatabase)$' ./cmd/cipherd
rc=$?
printf 'F4_STEP1_COMPOSITION_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
bash wipcheck/why.sh nats-people-first-path-ignores-the-judged-hash nats-people-listener-ignores-lost-authority nats-people-hub-ignores-lost-authority nats-people-refused-legacy-path-lapses nats-people-changed-list-refuses-the-connection nats-people-changed-list-is-not-judged nats-people-login-outlives-the-contact nats-people-contact-ends-public-authority nats-people-connection-has-no-member nats-people-unknown-member-reaches-the-path nats-people-path-store-has-no-source nats-people-held-store-has-no-source nats-people-changed-list-counted-as-an-outage
rc=$?
printf 'F4_STEP1_CONTROLS_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py
rc=$?
printf 'F4_RETRY_JUDGE_RED_EXIT %d\n' "$rc"
exit "$rc"
