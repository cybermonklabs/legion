#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py
rc=$?
printf 'F4_REVIEW_JUDGE_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
bash wipcheck/people-f4-applicability.sh
rc=$?
printf 'F4_REVIEW_PATCHES_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
for tags in '' testhooks; do
  go -C packages/envoy vet ${tags:+-tags "$tags"} ./internal/cipher/sessionpath ./internal/cipher/oauth ./cmd/cipherd
  rc=$?
  printf 'F4_REVIEW_VET_%s_EXIT %d\n' "${tags:-none}" "$rc"
  [[ "$rc" = 0 ]] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 ./internal/cipher/sessionpath
rc=$?
printf 'F4_REVIEW_PATH_TEST_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestAnIntrospectionThatAsksIsAnsweredTheStoredPathAndTheHubsJudgement|TestAListenersWordJudgesATokenAsTheHubDoesButForItsBinding|TestAListenersWordCountsTheWaitForTheSigningKeys|TestAListenersWordReachesTheStoreForASessionsTokenAlone|TestASessionWhoseTokensTheHubDoesNotTakeStartsOnTheOldPath)$' ./internal/cipher/oauth
rc=$?
printf 'F4_REVIEW_OAUTH_TEST_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestTheConfiguredSourceJudgesBothLoginStoresAndCountsAChangedList|TestASignInAtTheHubTakesOneTripForEachStatementToTheLoginsDatabase)$' ./cmd/cipherd
rc=$?
printf 'F4_REVIEW_COMPOSITION_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
bash wipcheck/why.sh nats-people-first-path-ignores-the-judged-hash nats-people-listener-ignores-lost-authority nats-people-refused-legacy-path-lapses nats-session-path-first-side-asks-only-for-native nats-session-path-first-side-asks-the-setting nats-session-path-first-side-does-not-renew nats-session-path-first-side-for-a-refused-login nats-session-path-first-side-judges-the-token-first nats-session-path-first-side-leaves-a-refused-login-to-lapse nats-session-path-first-side-names-no-programs nats-session-path-first-side-renews-by-writing-legacy nats-session-path-first-side-renews-the-new-path nats-session-path-first-side-stores-nothing nats-session-path-first-side-told-a-path-not-kept nats-session-path-first-side-told-legacy-unstored nats-session-path-first-side-whatever-the-token-was-told nats-session-path-first-side-without-the-person nats-session-path-second-first-connection-overwrites
rc=$?
printf 'F4_REVIEW_CONTROLS_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 --spawn_strategy=local //:gazelle
rc=$?
printf 'F4_REVIEW_GAZELLE_EXIT %d\n' "$rc"
if [[ "$rc" = 0 ]]; then
  git diff -- packages/envoy/cmd/cipherd/BUILD.bazel packages/envoy/internal/cipher/config/BUILD.bazel packages/envoy/internal/cipher/natscallout/BUILD.bazel packages/envoy/internal/cipher/sessionpath/BUILD.bazel packages/envoy/internal/cipher/oauth/BUILD.bazel packages/envoy/internal/cipher/projectaccess/BUILD.bazel
fi
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m shutdown
exit "$rc"
