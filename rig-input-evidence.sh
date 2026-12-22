#!/usr/bin/env bash
set -euo pipefail
bazel=$(mktemp)
curl -fsSL https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 -o "$bazel"
echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  $bazel" | sha256sum -c -
chmod +x "$bazel"
for input in //scripts/e2e/lib:{answers-cursor-timing.ts,dispatch-results-rig.ts,port-range.sh} //packages/dispatch:{fake_github,fake_envoy,e2e/fake-listener-account-token}; do
    tests='set(//scripts:answers_cursor_test //scripts:check_states_publish_test //scripts:dispatch_claimant_delivery_test //scripts:typed_block_parity_test //scripts:verification_results_test)'
    echo "$input:"
    "$bazel" query --noimplicit_deps --notool_deps "rdeps($tests,$input) intersect $tests"
done
