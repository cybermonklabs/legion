#!/usr/bin/env bash
set -euo pipefail
exec "${TEST_SRCDIR:?}/_main/packages/envoy/scripts/database_skips_check" "${1:?}"
