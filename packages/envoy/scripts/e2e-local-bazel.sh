#!/usr/bin/env bash
# Run the native local acceptance path from the target's tree of declared files (with-tools.sh's
# source_tree, the working directory checkout.sh gives it), with the node_modules bun_checkout
# published into that tree, on the listener, natsd and fixturebuckets Bazel built: $1 is the path,
# from the root, of their directory (//packages/envoy/scripts:e2e_local_binaries), which the tree
# holds too. The tree is the test's own, so out/e2e is too; the run's records go to the test's
# undeclared outputs on success or failure.
set -euo pipefail

binaries=${1:?usage: e2e-local-bazel.sh <path from the root of the binaries directory>}
status=0
bash packages/envoy/scripts/e2e-local.sh --binaries "$PWD/$binaries" || status=$?
if [ -d packages/envoy/out/e2e ]; then
  mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR/e2e"
  # Keep the run's records, not its JetStream store, FIFOs or lock file.
  find packages/envoy/out/e2e -maxdepth 1 -type f ! -name run.lock \
    -exec cp -t "$TEST_UNDECLARED_OUTPUTS_DIR/e2e" -- {} +
fi
exit "$status"
