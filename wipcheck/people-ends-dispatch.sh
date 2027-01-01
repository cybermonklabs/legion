#!/usr/bin/env bash
# people-ends-dispatch.sh BASE LABEL...: the named Bazel tests with the whole output of a failed shard
set -uo pipefail
base=$1; shift
. .github/scripts/ci-tools.sh
tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
snapshots=$(mktemp -d)/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"; printf 'ENDS_STAGED_EXIT %d\n' "$?"
"${B[@]}" test --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_SNAPSHOTS="$snapshots" --jobs=4 --local_test_jobs=2 --spawn_strategy=local --keep_going --test_output=errors --experimental_ui_max_stdouterr_bytes=8388608 "$@"
code=$?
for log in $(find -L bazel-testlogs/packages/envoy/internal/dispatch/api -name test.log 2>/dev/null); do
  grep -q -E '^\s*--- FAIL|^panic|^FAIL' "$log" && { printf 'FAILED_LOG %s\n' "$log"; grep -n -E -A12 '^\s*--- FAIL|^panic:' "$log" | cut -c1-600 | head -80; }
done
printf 'ENDS_BAZEL_TEST_EXIT %d\n' "$code"
"${B[@]}" shutdown; exit "$code"
