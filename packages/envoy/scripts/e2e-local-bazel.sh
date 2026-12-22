#!/usr/bin/env bash
# Run the local acceptance path in the declared source tree and save its evidence.
set -euo pipefail

workspace="${LEGION_TEST_CHECKOUT:?e2e_local requires the source_tree tool}"
binaries="${TEST_SRCDIR:?e2e_local runs under Bazel}/_main/${1:?expected the binaries runfile}"
cd "$workspace"
status=0
bash packages/envoy/scripts/e2e-local.sh --binaries "$binaries" || status=$?
if [ -d packages/envoy/out/e2e ]; then
  mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR/e2e"
  # Keep the run's records, not its compiled binaries, JetStream store, FIFOs or lock file.
  find packages/envoy/out/e2e -maxdepth 1 -type f \
    ! -name listener ! -name natsd ! -name fixturebuckets ! -name run.lock \
    -exec cp -t "$TEST_UNDECLARED_OUTPUTS_DIR/e2e" -- {} +
fi
exit "$status"
