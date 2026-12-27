#!/usr/bin/env bash
# Scratch probe, never merged: analyse every Go test binary for recording and name what fails.
# The tree probe's filter printed no target for the one that did not analyse, so this one prints
# every error line as Bazel writes it, and analyses only: it executes no action.
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
bazel query 'kind("go_test_binary rule", //packages/... + //tools/... + //bazel/...)' 2>/dev/null > "$RUNNER_TEMP/binaries"
echo "PROBE binaries $(wc -l < "$RUNNER_TEMP/binaries")"
for setting in true false; do
  bazel build --config=ci --//bazel/go:record=$setting -k --nobuild --target_pattern_file="$RUNNER_TEMP/binaries" > "$RUNNER_TEMP/analyse-$setting.log" 2>&1
  echo "PROBE record=$setting analysis exit $?"
  grep -E '^ERROR|^INFO: (Build succeeded|Found|Analyzed)|Analysis of target|analysis of target|skipp|ncompatible' "$RUNNER_TEMP/analyse-$setting.log" | cut -c1-500 | head -40
  # Which label of the 845 the configuration drops: cquery leaves out what build cannot analyse.
  bazel cquery --config=ci --//bazel/go:record=$setting --output=label "set($(tr '\n' ' ' < "$RUNNER_TEMP/binaries"))" 2>/dev/null | sed 's/ (.*//' | sort -u > "$RUNNER_TEMP/seen-$setting"
  echo "PROBE record=$setting cquery names $(wc -l < "$RUNNER_TEMP/seen-$setting") of the $(wc -l < "$RUNNER_TEMP/binaries"); the ones it drops:"
  comm -23 <(sort -u "$RUNNER_TEMP/binaries") "$RUNNER_TEMP/seen-$setting" | head -10
done
