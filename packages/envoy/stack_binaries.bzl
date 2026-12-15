"""What a Bun target sets that starts a live stack of packages/envoy-client/test.

STACK_BINARIES is //packages/envoy:stack_binaries, the Go commands the stacks start in one
directory (bazel/go/static_binaries.bzl), which the target holds in its data. STACK_BINARIES_ENV
names that directory by its runfiles path as LEGION_ENVOY_STACK_BIN, which
packages/envoy-client/test/envoy-stack.ts and packages/pi-envoy/scripts/smoke-role-takeover.sh read
under TEST_SRCDIR in place of building the commands with the host go, and as its
BUN_RUNNER_RUNFILE_ONLY_ twin, which keeps the directory out of the target's copy of the tree
(bazel/bun/runner.sh), so no target copies the binaries.
"""

STACK_BINARIES = "//packages/envoy:stack_binaries"

STACK_BINARIES_ENV = {
    "BUN_RUNNER_RUNFILE_ONLY_ENVOY_STACK_BIN": "$(rlocationpath %s)" % STACK_BINARIES,
    "LEGION_ENVOY_STACK_BIN": "$(rlocationpath %s)" % STACK_BINARIES,
}
