#!/usr/bin/env bash
# people-access-shard.sh BASE LABEL...: the named Bazel tests, and of each failing one the failed tests with the lines before them
set -uo pipefail
base=$1; shift
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit $?; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx3g)
snapshots=$(mktemp -d)/snapshots; python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"
"${B[@]}" test --build_tests_only --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_SNAPSHOTS="$snapshots" --jobs=16 --local_test_jobs=2 --local_resources=cpu=28 --local_resources=memory=56000 --keep_going --spawn_strategy=local --test_output=errors "$@" >/tmp/bt.log 2>&1; echo "SHARD_EXIT $?"
grep -aE '^//.*(PASSED|FAILED|TIMEOUT|FLAKY|NO STATUS)' /tmp/bt.log | tr -s ' ' | cut -c1-160
for log in $(grep -aoE '/[^ ()]*/test(_attempts/[^ ()]*)?\.log' /tmp/bt.log | sort -u); do
  echo "SHARD_LOG $log $(wc -l < "$log") lines"; grep -av 'storetest: dispatch_test_run' "$log" > /tmp/one.log
  grep -anE '^ *--- FAIL|^panic|^FAIL|^fatal error|WARNING: DATA RACE' /tmp/one.log | cut -c1-240 | head -n 30
  grep -aE -B14 '^ *--- FAIL' /tmp/one.log | cut -c1-700 | head -n 120
done
"${B[@]}" shutdown
