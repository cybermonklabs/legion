#!/usr/bin/env bash
# A target of build (2), the hooked build without the fix, of one package's fault cases
# (lastseqfault.bzl), run from the checkout's root (bazel/sh/checkout.sh):
#
#   lastseqfault-without-fix.sh <secondbuild> <listing> <binaries> <tests> <package>
#
# <secondbuild> is internal/lastseqfault/window/cmd/secondbuild, <listing> the file of the files
# <binaries> was built from (hooked_test_binaries' output group listing), and <binaries> the build
# directory of build (2), each a runfile's path from this repository's runfiles; <tests> and
# <package> are forced-order.sh's. secondbuild reads the window from the head's files, not from the
# build directory, so a directory that says the window is closed cannot hide an open one.
set -euo pipefail

[ $# -eq 5 ] || {
  echo "usage: lastseqfault-without-fix.sh <secondbuild> <listing> <binaries> <tests> <package>" >&2
  exit 2
}
check=$TEST_SRCDIR/_main/$1
listing=$TEST_SRCDIR/_main/$2
binaries=$TEST_SRCDIR/_main/$3
tests=$4
package=$5

window=$("$check" inputs -build "$binaries" -listing "$listing")
if [ "$window" = closed ]; then
  echo "lastseqfault-without-fix.sh: the head is outside the two-build window, so no trial runs on build (2)" >&2
  exit 0
fi
packages/envoy/scripts/forced-order.sh -C packages/envoy -binaries "$binaries" -tests "$tests" -timeout "${TEST_TIMEOUT}s" "$package"
# The census runs no trial, so it writes no report.
if [ -z "${LASTSEQFAULT_SLICES+set}" ]; then
  "$check" report -build "$binaries" -tests "$tests" -report "$TEST_UNDECLARED_OUTPUTS_DIR/lastseqfault-report.jsonl"
fi
