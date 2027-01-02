#!/usr/bin/env bash
set -euo pipefail

exec python3 -B "${TEST_SRCDIR}/_main/scripts/check-proofs/check_proofs_test.py" -v IncludedProceduresTest
