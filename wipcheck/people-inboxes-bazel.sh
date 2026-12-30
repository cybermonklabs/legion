#!/usr/bin/env bash
# people-inboxes-bazel.sh [--gazelle] LABEL...: the named Bazel tests, all of them even if one fails, with the assertion of each failure; --gazelle also shows what Gazelle would write
set -uo pipefail
printf 'INBOXES_BAZEL_HEAD %s\n' "$(git rev-parse HEAD)"
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
bad=0
report() { printf 'INBOXES_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
if [ "$1" = --gazelle ]; then
  shift
  "${B[@]}" run --jobs=4 --local_resources=cpu=4 --local_resources=memory=6144 --spawn_strategy=local //:gazelle >/tmp/gz.log 2>&1; report GAZELLE $?
  git diff | head -60; git diff --quiet; report BUILD_FILES_CURRENT $?
fi
"${B[@]}" test --build_tests_only --jobs=8 --local_test_jobs="${JOBS:-3}" --keep_going --spawn_strategy=local --test_output=errors --test_summary=terse "$@" >/tmp/bt.log 2>&1; report TEST $?
grep -E '^//.*(FAILED|TIMEOUT|FLAKY|NO STATUS)|^FAIL|^ERROR|--- FAIL|_test\.go:[0-9]+: |^Executed|^panic' /tmp/bt.log | cut -c1-500 | tail -n 150
"${B[@]}" shutdown
printf 'INBOXES_BAZEL_EXIT %d\n' "$bad"; exit "$bad"
