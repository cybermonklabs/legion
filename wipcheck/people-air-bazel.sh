#!/usr/bin/env bash
# people-air-bazel.sh LABEL...: whether Gazelle would write another build file, and the named Bazel tests with the time of each shard
set -uo pipefail
printf 'AIR_BAZEL_HEAD %s\n' "$(git rev-parse HEAD)"
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
bad=0
report() { printf 'AIR_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
"${B[@]}" run --jobs=4 --local_resources=cpu=4 --local_resources=memory=6144 --spawn_strategy=local //:gazelle >/tmp/gz.log 2>&1; report GAZELLE $?
git diff | head -60; git diff --quiet; report BUILD_FILES_CURRENT $?
"${B[@]}" test --jobs=4 --local_test_jobs=1 --spawn_strategy=local --test_output=errors --test_summary=detailed "$@" >/tmp/bt.log 2>&1; report TEST $?
grep -E '^//|^FAIL|^ERROR|PASSED|FAILED|TIMEOUT|--- FAIL|_test\.go:[0-9]+: |cap [0-9]+ s|^  .*(FAILED|PASSED)' /tmp/bt.log | cut -c1-400 | tail -n 50
"${B[@]}" shutdown
printf 'AIR_BAZEL_EXIT %d\n' "$bad"; exit "$bad"
