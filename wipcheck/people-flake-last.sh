#!/usr/bin/env bash
# people-flake-last.sh RUNS: the guard with and without the repair, both tests of the refused settings whole, and the shards of cipherd_test RUNS times on this state and on its parent, main
set -uo pipefail
runs=$1
bash wipcheck/people-flake-guard.sh
git diff --quiet || { echo LAST_TREE_NOT_CLEAN; exit 1; }
(cd packages/envoy && go test -tags testhooks -count=1 -v -run '^(TestProductionBinariesRefuseTheTestTimeUnit|TestBrokerWithTestTimeUnitStartsLocallyAndStillRefusesProduction)$' ./cmd/cipherd >/tmp/refused.log 2>&1; printf 'LAST_REFUSED_EXIT %d\n' "$?"; printf 'LAST_REFUSED passed %d failed %d\n' "$(grep -acE -- '--- PASS' /tmp/refused.log)" "$(grep -acE -- '--- FAIL' /tmp/refused.log)"; grep -aE '^.?(--- (PASS|FAIL)|ok|FAIL)' /tmp/refused.log | cut -c1-200)
. .github/scripts/ci-tools.sh
tools=$(mktemp -d)
command -v bazel >/dev/null || { ci_tools_fetch bazel "$tools/bazel" && chmod +x "$tools/bazel" && export PATH="$tools:$PATH"; }
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
P=//packages/envoy/cmd/cipherd
shards=("$P:cipherd_test"); for n in 2 3 4 5 6 7 8; do shards+=("$P:cipherd_test_shard_$n"); done
measure() {
  "${B[@]}" build --config=ci --jobs=8 --local_resources=cpu=8 --spawn_strategy=local "${shards[@]}" >/tmp/build.log 2>&1; printf 'LAST_%s_BUILD_EXIT %d\n' "$1" "$?"
  "${B[@]}" test --config=ci --jobs=8 --local_resources=cpu=8 --local_test_jobs=3 --flaky_test_attempts=1 --runs_per_test="$runs" --cache_test_results=no --spawn_strategy=local --test_output=errors --test_summary=detailed "${shards[@]}" >/tmp/bt.log 2>&1; printf 'LAST_%s_TEST_EXIT %d\n' "$1" "$?"
  grep -aE '^//|Stats over|^ERROR' /tmp/bt.log | cut -c1-200 | sed "s/^/LAST_$1 /"
  grep -aoE -- '--- FAIL: Test[A-Za-z0-9]+ ' /tmp/bt.log | sort | uniq -c | sed "s/^/LAST_$1 /"
  printf 'LAST_%s_TRY_AGAIN %d\n' "$1" "$(grep -acE 'session_lists_live_test\.go:[0-9]+: the token of ses_that_moves_there_and_back .*try_again' /tmp/bt.log)"
}
measure MINE
git checkout HEAD^ -- packages docs bazel || { echo LAST_NO_PARENT; exit 1; }
printf 'LAST_MAIN_IS %s\n' "$(git rev-parse HEAD^)"
measure MAIN
"${B[@]}" shutdown
