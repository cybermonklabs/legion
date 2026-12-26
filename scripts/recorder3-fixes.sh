#!/usr/bin/env bash
# Scratch probe, never merged: the four faults the tree-wide build found, each at its smallest target.
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
noise='^\[|^Analyzing|^Computing|^Loading|^INFO: (Repo|Build Event|Invocation)'
binaries=(
  //packages/envoy/internal/dispatch/accesslog:accesslog_test_inner
  //packages/envoy/internal/cipher/policy:policy_test_inner
  //packages/daemon/internal/testpg/sqlcheck:sqlcheck_test_inner
  //packages/daemon/internal/agentsession/executor:executor_test_inner
  //packages/daemon/internal/agentsession/e2e:e2e_tooluser_test_inner
  //bazel/controltest/fixture:fixture_test_inner
)
echo "PROBE binaries compiled for recording"
bazel build --config=ci -k --//bazel/go:record=true --output_groups=compilation_outputs "${binaries[@]}" > "$RUNNER_TEMP/build.log" 2>&1
echo "PROBE exit $?"
grep -v -E "$noise" "$RUNNER_TEMP/build.log" | cut -c1-700 | tail -40

echo "PROBE tests"
f=//tools/recordfixture
bazel test --config=ci -k //:gazelle_test $f:recordfixture_test $f:recordfixture_test_shard_2 $f:recordfixture_test_record $f:recordfixture_test_record_shard_2 $f:recordfixture_part_test \
  //tools/reusego/record:record_test //bazel/controltest/fixture:fixture_test //bazel/controltest:control_rebuilt_test_source //bazel/controltest:control_rebuilt_library > "$RUNNER_TEMP/test.log" 2>&1
echo "PROBE exit $?"
grep -v -E "$noise" "$RUNNER_TEMP/test.log" | cut -c1-500 | tail -60
echo "PROBE control tests and the fixture under the setting"
bazel test --config=ci -k --//bazel/go:record=true $f:recordfixture_test $f:recordfixture_test_shard_2 //bazel/controltest/fixture:fixture_test //bazel/controltest:control_rebuilt_test_source //bazel/controltest:control_rebuilt_library > "$RUNNER_TEMP/test.log" 2>&1
echo "PROBE exit $?"
grep -v -E "$noise" "$RUNNER_TEMP/test.log" | cut -c1-500 | tail -40

echo "PROBE inventory"
git fetch -q --no-tags origin "$1"
LEGION_BASE_SHA=$1 BAZEL=$RUNNER_TEMP/bazel bash bazel/check-inventory.sh > "$RUNNER_TEMP/inventory.log" 2>&1
echo "PROBE inventory exit $?"
grep -v -E "$noise" "$RUNNER_TEMP/inventory.log" | cut -c1-500 | tail -30
