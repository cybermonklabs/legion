#!/usr/bin/env bash
set -euo pipefail
absent=${TEST_SRCDIR:?}/${NATIVE_CLOCK_ABSENT:?}
if [[ ! -f $absent ]]; then
  echo "native_clock_absent_test: $absent does not exist" >&2
  exit 1
fi
if [[ -s $absent ]]; then
  cat -- "$absent" >&2
  exit 1
fi
