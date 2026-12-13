#!/usr/bin/env bash
# Leave comparison validation to the binary so a no-base run never supplies a synthetic base.
set -euo pipefail

bin=${1:?usage: check.sh <edited-migrations-binary>}
if [ ! -x "$bin" ] && [ -n "${TEST_SRCDIR:-}" ] && [ -x "$TEST_SRCDIR/_main/$bin" ]; then
  bin="$TEST_SRCDIR/_main/$bin"
fi

if [ "${CI_COMPARISON_KIND+set}" = set ]; then
  if [ -n "${LEGION_BASE_SHA:-}" ]; then
    exec "$bin" --base "$LEGION_BASE_SHA"
  fi
  exec "$bin"
fi
exec "$bin" --base "${LEGION_BASE_SHA:-}"
