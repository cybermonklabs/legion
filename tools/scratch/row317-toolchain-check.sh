#!/usr/bin/env bash
# Usage: row317-toolchain-check.sh
#
# Links and runs //bazel/sh:test_path_refuse with the toolchain this checkout registers for the
# machine, prints that toolchain's zig version, and runs the patched zig-wrapper.zig's own tests
# under it.
set -u -o pipefail

bindir=$(mktemp -d "${RUNNER_TEMP:-/tmp}/row317-bin.XXXXXXXX")
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 2
chmod 755 "$bindir/bazel"
bz() { "$bindir/bazel" --host_jvm_args=-Xmx4g "$@"; }

echo "== $(git rev-parse HEAD) on $(uname -m), nproc $(nproc)"
bz build --config=ci //bazel/sh:test_path_refuse 2>&1 | tail -n 20
build=${PIPESTATUS[0]}
echo "build exit $build"
exec_root=$(bz info --config=ci execution_root)
output_base=$(bz info --config=ci output_base)
refuse=$exec_root/$(bz cquery --config=ci --output=files //bazel/sh:test_path_refuse 2>/dev/null)
readelf -lW "$refuse" | grep -oE 'interpreter: [^]]+'
"$refuse"
echo "test_path_refuse exit $? (127 expected)"
zig_config=$output_base/external/hermetic_cc_toolchain++toolchains+zig_config
echo "zig version: $("$zig_config/zig" version)"
zig_test=$(mktemp -d "${RUNNER_TEMP:-/tmp}/row317-zigtest.XXXXXXXX")
(cd "$zig_test" && ZIG_GLOBAL_CACHE_DIR=$zig_test/cache ZIG_LOCAL_CACHE_DIR=$zig_test/cache \
  "$zig_config/zig" test "$output_base/external/hermetic_cc_toolchain+/toolchain/zig-wrapper.zig")
echo "zig test zig-wrapper.zig exit $?"
bz shutdown
exit "$build"
