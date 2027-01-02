#!/usr/bin/env bash
# people-ends-bazel.sh BASE LABEL...: whether Gazelle would write another build file, the lint of the migrations that the tree adds to BASE, and the named Bazel tests, all of them even if one fails
set -uo pipefail
base=$1; shift
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx3g)
bad=0
report() { printf 'ENDS_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
printf 'ENDS_BAZEL_HEAD %s\n' "$(git rev-parse HEAD)"
if [ -z "${ENDS_NO_GAZELLE:-}" ]; then
  "${B[@]}" run --jobs=8 --spawn_strategy=local //:gazelle >/tmp/gz.log 2>&1; report GAZELLE $?
  git diff; git diff --quiet; report BUILD_FILES_CURRENT $?
fi
snapshots=$(mktemp -d)/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"; report STAGED $?
"${B[@]}" test --build_tests_only --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_SNAPSHOTS="$snapshots" --jobs=16 --local_test_jobs="${JOBS:-6}" --local_resources=cpu="${ENDS_CPUS:-28}" --local_resources=memory="${ENDS_MEMORY:-56000}" \
  --keep_going --spawn_strategy=local --test_output=errors //packages/envoy:squawk_migrations "$@" >/tmp/bt.log 2>&1; report BAZEL_TEST $?
grep -aE '^//.*(PASSED|FAILED|TIMEOUT|FLAKY|NO STATUS)' /tmp/bt.log | tr -s ' ' | cut -c1-160
grep -aE '^ERROR|^ *--- FAIL|_test\.go:[0-9]+: |^Executed|^panic|cap [0-9]+ s [(]' /tmp/bt.log | grep -v 'storetest: ' | cut -c1-500 | tail -n 150
if [ -n "${ENDS_LOGS:-}" ]; then
  for log in $(grep -aoE '/[^ ()]*/test(_attempts/[^ ()]*)?\.log' /tmp/bt.log | sort -u); do
    echo "ENDS_LOG $log $(wc -l < "$log") lines"; grep -anE -- '--- FAIL|^panic|FATAL|PANIC|out of memory|signal|Killed|timed out|refused|_test\.go:[0-9]+: ' "$log" | cut -c1-360 | head -n 40; echo ENDS_LOG_TAIL; tail -n 40 "$log" | cut -c1-360
  done
fi
"${B[@]}" shutdown
printf 'ENDS_BUILD_EXIT %d\n' "$bad"; exit "$bad"
