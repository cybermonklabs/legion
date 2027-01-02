#!/usr/bin/env bash
# people-losshub-together.sh: every part of cipherd_test at once in Bazel, uncached, with the time of each
set -uo pipefail
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit 1; chmod +x "$tools/bazel"
B=("$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
"${B[@]}" test --build_tests_only --jobs=8 --keep_going --spawn_strategy=local --nocache_test_results --test_output=errors --test_summary=short //packages/envoy/cmd/cipherd/... >/tmp/bt.log 2>&1; echo "together $?"
grep -E '^//|^FAIL|^ERROR|--- FAIL|^Executed|^panic|_test\.go:[0-9]+: ' /tmp/bt.log | grep -v '_test\.go:[0-9]*: [<>] ' | cut -c1-500 | tail -n 150
"${B[@]}" shutdown
