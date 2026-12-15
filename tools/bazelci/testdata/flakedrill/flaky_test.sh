#!/usr/bin/env bash
# The drill's flaky test: an attempt that finds no marker leaves one and fails, and the next
# attempt, which finds it, passes. The flake-drill job empties $FLAKE_DRILL_MARKER_DIR before Bazel
# starts, so each drill run fails once and passes once.
set -euo pipefail
marker="${FLAKE_DRILL_MARKER_DIR:?the flake-drill configuration sets FLAKE_DRILL_MARKER_DIR}/flaky_test.tried"
if [ ! -e "$marker" ]; then
  touch "$marker"
  echo "flaky_test: the first attempt fails"
  exit 1
fi
echo "flaky_test: the attempt after it passes"
