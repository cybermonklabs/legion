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
form=(--jobs=4 --local_test_jobs=1)
[ -z "${QUIET_CI:-}" ] || form=(--config=ci --jobs=8 --local_resources=cpu=8 --flaky_test_attempts=1)
printf 'QUIET_FORM %s\n' "${form[*]}"
"${B[@]}" test "${form[@]}" --spawn_strategy=local --test_output=errors --test_summary=detailed "$@" >/tmp/bt.log 2>&1; report TEST $?
quiet='> (POST|GET|CONNECT|PUT) | INFO | WARN |^ *(< |nats |[0-9]+ )|^\s*$|"severity":"(INFO|WARNING)"'
grep -E '^//|^FAIL|^ERROR|cap [0-9]+ s' /tmp/bt.log | cut -c1-400
grep -E 'Stats over|^  +(PASSED|FAILED)' /tmp/bt.log | cut -c1-300
logs=$("${B[@]}" info ${QUIET_CI:+--config=ci} bazel-testlogs 2>/dev/null)
for x in $(find -L "$logs" -path '*quiet_migration*' -name test.xml | sort -V); do printf 'QUIET_TIME %s %s\n' "${x#*cmd/cipherd/}" "$(grep -oE '<testsuite[^>]* time="[0-9.]+"' "$x" | grep -oE 'time="[0-9.]+"' | sort -u | head -n 1)"; done
find -L "$logs" -path '*quiet_migration*' -name test.log | sort -V | while read -r l; do printf 'QUIET_WATCH %s %s\n' "$(echo "${l#*cmd/cipherd/cipherd_quiet_migration_}" | sed 's/_test.*run_\([0-9]*\)_.*/ \1/;s/_test.*//')" "$(grep -hoE "the watch's questions took.*|refused .* no lock.*" "$l" | cut -c1-260 | tr '\n' '|')"; done
sed -n 's/^FAIL: .*(see \(.*\/test.log\)).*/\1/p' /tmp/bt.log | sort -u | while read -r log; do printf 'QUIET_LOG %s\n' "$log"; grep -nE '_test\.go:[0-9]+: |--- (PASS|FAIL)|^panic|gave up waiting|testdb\.go' "$log" | grep -vE "$quiet|: > (POST|GET|CONNECT|PUT|DELETE) " | grep -v 'end of the goroutine stacks' | cut -c1-900 | head -n 80; grep -A400 'the release before answers' "$log" | grep -vE '"severity":"INFO"|> (POST|GET|CONNECT|PUT) ' | cut -c1-900 | head -n 60; printf 'QUIET_LOG_END\n'; done
"${B[@]}" shutdown
printf 'QUIET_BAZEL_EXIT %d\n' "$bad"; exit "$bad"
