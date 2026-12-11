#!/usr/bin/env bash
# Run edited-migrations over the checkout, preserving its validation and exit status.
# BASE supplies --base unless CI_COMPARISON_KIND is set without a non-empty BASE;
# the binary decides whether those inputs describe a valid comparison or no-base run.
# checkout.sh changes to the checkout root, so resolve Bazel's binary path in runfiles.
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
