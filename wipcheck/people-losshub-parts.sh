#!/usr/bin/env bash
# people-losshub-parts.sh BASE LABEL...: Gazelle, the checks of the migrations against BASE, each new part of cipherd_test alone, and then LABEL... together, with the time of each
set -uo pipefail
base=$1; shift
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit 1; chmod +x "$tools/bazel"
B=("$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
shown() { grep -E '^//|^FAIL|^ERROR|--- FAIL|^Executed|^panic|_live_test\.go:[0-9]+: ' /tmp/bt.log | grep -v '_test\.go:[0-9]*: [<>] ' | cut -c1-500 | tail -n 150; }
T=(test --build_tests_only --jobs=8 --keep_going --spawn_strategy=local --nocache_test_results --test_output=errors --test_summary=short)
"${B[@]}" run --jobs=4 --local_resources=cpu=4 --local_resources=memory=6144 --spawn_strategy=local //:gazelle >/tmp/gz.log 2>&1; echo "gazelle $?"
git diff | head -60; git diff --quiet; echo "build files current $?"; git checkout -q .
git fetch -q --depth=1 origin "$base"; python3 bazel/stage-change-base.py "$base" "$TMPDIR/base" >/tmp/stage.log 2>&1 || cat /tmp/stage.log
"${B[@]}" "${T[@]}" --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_SNAPSHOTS="$TMPDIR/base" //packages/envoy:squawk_migrations //packages/envoy:edited_migrations >/tmp/bt.log 2>&1; echo "migrations $?"; shown
for part in away door notes; do
  "${B[@]}" "${T[@]}" //packages/envoy/cmd/cipherd:cipherd_loss_${part}_test >/tmp/bt.log 2>&1; echo "$part alone $?"; shown
done
[ $# = 0 ] || { "${B[@]}" "${T[@]}" --local_test_jobs=3 "$@" >/tmp/bt.log 2>&1; echo "together $?"; shown; }
"${B[@]}" shutdown
