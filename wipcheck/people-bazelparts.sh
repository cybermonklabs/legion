#!/usr/bin/env bash
# people-bazelparts.sh TARGET...: Gazelle, and then these targets in Bazel
set -uo pipefail
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit 1; chmod +x "$tools/bazel"
B=("$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
"${B[@]}" run --jobs=4 --local_resources=cpu=4 --local_resources=memory=6144 --spawn_strategy=local //:gazelle >/tmp/gz.log 2>&1; echo "gazelle $?"; git diff | grep "^[-+]"; git checkout -q .
"${B[@]}" test --build_tests_only --jobs=8 --keep_going --spawn_strategy=local --nocache_test_results --test_output=summary "$@" >/tmp/bt.log 2>&1; echo "joined $?"
grep -E '^//|^Executed|^ERROR' /tmp/bt.log; logs=$("${B[@]}" info bazel-testlogs 2>/dev/null)
grep -E '^//.*FAILED' /tmp/bt.log | awk '{print $1}' | while read -r t; do t=${t#//}; tr -d '\026' <"$logs/${t%%:*}/${t##*:}/test.log" | grep -E -- '--- FAIL|_test\.go:[0-9]+: ' | grep -v ' [<>] ' | cut -c1-500 | tail -30; done
"${B[@]}" shutdown
