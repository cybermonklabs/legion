#!/usr/bin/env bash
# Run edited-migrations over the checkout, preserving its validation and exit status.
# BASE supplies --base unless the no-base fact is set without a non-empty BASE.
# The binary validates both inputs. checkout.sh starts this wrapper at the checkout root.
set -euo pipefail

bin=${1:?usage: check.sh <edited-migrations-binary>}
if [ ! -x "$bin" ] && [ -n "${TEST_SRCDIR:-}" ] && [ -x "$TEST_SRCDIR/_main/$bin" ]; then
  bin="$TEST_SRCDIR/_main/$bin"
fi

if [ "${CI_COMPARISON_KIND+set}" = set ]; then
  if [ -n "${BASE:-}" ]; then
    exec "$bin" --base "$BASE"
  fi
  exec "$bin"
fi
exec "$bin" --base "${BASE:-}"
