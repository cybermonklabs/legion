#!/usr/bin/env bash
# people-quiet-bazel.sh [LABEL...]: the build files as Gazelle writes them, and the named Bazel tests with the time of each shard
set -uo pipefail
printf 'QUIET_BAZEL_HEAD %s\n' "$(git rev-parse HEAD)"
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
bad=0
report() { printf 'QUIET_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
"${B[@]}" run --jobs=4 --local_resources=cpu=4 --local_resources=memory=6144 --spawn_strategy=local //:gazelle >/tmp/gz.log 2>&1; report GAZELLE $?
git diff; git diff --quiet; report BUILD_FILES_CURRENT $?
[ $# = 0 ] && { "${B[@]}" shutdown; exit "$bad"; }
"${B[@]}" test --jobs=4 --local_test_jobs=1 --spawn_strategy=local --test_output=errors --test_summary=detailed "$@" >/tmp/bt.log 2>&1; report TEST $?
grep -E '^//|^FAIL|^ERROR|--- FAIL|_test\.go:[0-9]+: |; cap [0-9]+ s' /tmp/bt.log | cut -c1-400 | tail -n 60
"${B[@]}" shutdown
printf 'QUIET_BAZEL_EXIT %d\n' "$bad"; exit "$bad"
