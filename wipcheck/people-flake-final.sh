#!/usr/bin/env bash
# people-flake-final.sh: guard and vet of cmd/cipherd, Gazelle, and every small and medium target of cmd/cipherd once in the form of ci, with the time of each
set -uo pipefail
bash wipcheck/people-flake-guard.sh
git diff --quiet || { echo FINAL_TREE_NOT_CLEAN; git status --short; }
. .github/scripts/ci-tools.sh
tools=$(mktemp -d)
command -v bazel >/dev/null || { ci_tools_fetch bazel "$tools/bazel" && chmod +x "$tools/bazel" && export PATH="$tools:$PATH"; }
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
"${B[@]}" run --jobs=4 --local_resources=cpu=4 --local_resources=memory=6144 --spawn_strategy=local //:gazelle >/tmp/gz.log 2>&1; printf 'FINAL_GAZELLE_EXIT %d\n' "$?"
git diff --stat; git diff --quiet; printf 'FINAL_BUILD_FILES_CURRENT %d\n' "$?"
P=//packages/envoy/cmd/cipherd:all
"${B[@]}" build --config=ci --build_tests_only --test_size_filters=small,medium --jobs=8 --local_resources=cpu=8 --spawn_strategy=local "$P" >/tmp/build.log 2>&1; printf 'FINAL_BUILD_EXIT %d\n' "$?"
"${B[@]}" test --config=ci --build_tests_only --test_size_filters=small,medium --jobs=8 --local_resources=cpu=8 --local_test_jobs="${JOBS:-3}" --flaky_test_attempts=1 --cache_test_results=no --spawn_strategy=local --test_output=errors --test_summary=short "$P" >/tmp/bt.log 2>&1; printf 'FINAL_TEST_EXIT %d\n' "$?"
grep -aE '^//|^Executed|^ERROR' /tmp/bt.log | cut -c1-200
printf 'FINAL_FAILS\n'
grep -aE -- '--- FAIL|^panic|_test\.go:[0-9]+: .*(deadline|gave up|want )' /tmp/bt.log | grep -avE ': > ' | cut -c1-400 | awk 'NR<80'
"${B[@]}" shutdown
