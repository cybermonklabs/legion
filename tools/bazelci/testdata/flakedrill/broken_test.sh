#!/usr/bin/env bash
# The drill's broken test: it passes, unless FLAKE_DRILL_BREAK is 1, and then it fails on every
# attempt. The variable is an input of its key, so its failing key is not its passing key.
set -euo pipefail
if [ "${FLAKE_DRILL_BREAK:-}" = 1 ]; then
  echo "broken_test: FLAKE_DRILL_BREAK is 1, so every attempt fails"
  exit 1
fi
echo "broken_test: passes"
