#!/usr/bin/env bash
# Runs the three vets of packages/envoy with the Bazel that .github/ci-tools.yaml pins.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
bin=$(mktemp -d)
curl -fsSL --retry 3 --max-time 300 -o "$bin/bazel" https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64
echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  $bin/bazel" | sha256sum -c -
chmod +x "$bin/bazel"
rc=0
"$bin/bazel" --output_user_root="${TMPDIR:-/tmp}/bazel-root" test --config=ci --jobs="$(nproc)" --local_resources=cpu="$(nproc)" --local_resources=memory=24000 --test_output=errors \
	//packages/envoy:go_vet_linux //packages/envoy:go_vet_darwin //packages/envoy:code_rules_vet || rc=$?
"$bin/bazel" --output_user_root="${TMPDIR:-/tmp}/bazel-root" shutdown || true
echo "VETS exit $rc"
exit $rc
