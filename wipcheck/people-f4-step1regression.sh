#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py
rc=$?
printf 'F4_RETRY_JUDGE_GREEN_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
bash wipcheck/people-f4-applicability.sh
rc=$?
printf 'F4_STEP1_PATCHES_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
for tags in '' testhooks; do
  go -C packages/envoy vet ${tags:+-tags "$tags"} ./internal/cipher/natscallout ./internal/cipher/sessionpath ./internal/cipher/config ./internal/cipher/oauth ./cmd/cipherd
  rc=$?
  printf 'F4_STEP1_VET_%s_EXIT %d\n' "${tags:-none}" "$rc"
  [[ "$rc" = 0 ]] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 ./internal/cipher/natscallout ./internal/cipher/sessionpath ./internal/cipher/config
rc=$?
printf 'F4_STEP1_PACKAGES_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
go -C packages/envoy test -tags testhooks -count=1 -run '^(TestAnIntrospectionThatAsksIsAnsweredTheStoredPathAndTheHubsJudgement|TestAListenersWordJudgesATokenAsTheHubDoesButForItsBinding|TestAListenersWordCountsTheWaitForTheSigningKeys|TestAListenersWordReachesTheStoreForASessionsTokenAlone|TestASessionWhoseTokensTheHubDoesNotTakeStartsOnTheOldPath)$' ./internal/cipher/oauth
rc=$?
printf 'F4_STEP1_OAUTH_EXIT %d\n' "$rc"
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
printf 'F4_STEP1_GAZELLE_EXIT %d\n' "$rc"
if [[ "$rc" = 0 ]]; then
  git diff -- packages/envoy/cmd/cipherd/BUILD.bazel packages/envoy/internal/cipher/config/BUILD.bazel packages/envoy/internal/cipher/natscallout/BUILD.bazel packages/envoy/internal/cipher/sessionpath/BUILD.bazel packages/envoy/internal/cipher/oauth/BUILD.bazel packages/envoy/internal/cipher/projectaccess/BUILD.bazel
fi
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m shutdown
exit "$rc"
