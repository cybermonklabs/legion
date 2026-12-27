#!/usr/bin/env bash
# Scratch probe, never merged: every Go test binary compiled for recording.
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
bazel query 'kind("go_test_binary rule", //packages/... + //tools/... + //bazel/...)' 2>/dev/null > "$RUNNER_TEMP/binaries"
echo "PROBE binaries $(wc -l < "$RUNNER_TEMP/binaries")"
bazel build --config=ci --//bazel/go:record=true -k --output_groups=compilation_outputs --target_pattern_file="$RUNNER_TEMP/binaries" > "$RUNNER_TEMP/compile.log" 2>&1
echo "PROBE compile exit $?"
grep -E '^ERROR|^compilepkg:|^nogo:|could not|\.go:[0-9]+:[0-9]+:' "$RUNNER_TEMP/compile.log" | cut -c1-420 | sort -u | head -60
tail -6 "$RUNNER_TEMP/compile.log" | cut -c1-300
