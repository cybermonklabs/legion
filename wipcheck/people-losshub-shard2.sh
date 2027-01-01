#!/usr/bin/env bash
# people-losshub-shard.sh TARGET...: these targets of cmd/cipherd in Bazel, with the names of the failed tests and the whole log of each failed target packed
set -uo pipefail
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit 1; chmod +x "$tools/bazel"
B=("$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
"${B[@]}" test --build_tests_only --jobs=8 --keep_going --spawn_strategy=local --nocache_test_results --test_output=summary "${@/#///packages/envoy/cmd/cipherd:}" >/tmp/bt.log 2>&1; echo "shards $?"
grep -E '^//|^Executed|^ERROR' /tmp/bt.log
logs=$("${B[@]}" info bazel-testlogs 2>/dev/null)
for t in "$@"; do f=$logs/packages/envoy/cmd/cipherd/$t/test.log; tr -d '\026' <"$f" >/tmp/one.log; grep -E '^ *--- FAIL|^panic' /tmp/one.log && { echo FULL-BEGIN; gzip -9c /tmp/one.log | base64 -w 180; echo FULL-END; }; done
"${B[@]}" shutdown
