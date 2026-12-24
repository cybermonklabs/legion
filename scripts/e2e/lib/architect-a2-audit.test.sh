#!/usr/bin/env bash
set -euo pipefail

exec psql "${LEGION_TEST_PG_DSN:?the audit test needs its own PostgreSQL server}" -X -f "$(dirname "$0")/architect-a2.audit-test.sql"
