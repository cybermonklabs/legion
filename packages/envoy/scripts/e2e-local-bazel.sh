#!/usr/bin/env bash
# Run the native local acceptance path with its install and hard-coded out/e2e in a private copy,
# on the listener, natsd and fixturebuckets Bazel built: $1 is the runfiles path of their directory
# (//packages/envoy/scripts:e2e_local_binaries), which the copy holds too.
set -euo pipefail

binaries=${1:?usage: e2e-local-bazel.sh <runfiles path of the binaries directory>}
workspace="$TEST_TMPDIR/e2e-local"
mkdir -p "$workspace"
cp -RL "$TEST_SRCDIR/_main/." "$workspace/"
cd "$workspace"
export BUN_INSTALL_CACHE_DIR="$TEST_TMPDIR/bun-cache"
bun install --frozen-lockfile --ignore-scripts
status=0
bash packages/envoy/scripts/e2e-local.sh --binaries "$workspace/$binaries" || status=$?
if [ -d packages/envoy/out/e2e ]; then
  mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR/e2e"
  # Keep the run's records, not its JetStream store, FIFOs or lock file.
  find packages/envoy/out/e2e -maxdepth 1 -type f ! -name run.lock \
    -exec cp -t "$TEST_UNDECLARED_OUTPUTS_DIR/e2e" -- {} +
fi
exit "$status"
