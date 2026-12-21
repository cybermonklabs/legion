#!/usr/bin/env bash
# Run the real-process capability-check proof on a loopback PostgreSQL server with pgvector:
#   LEGION_TEST_PG_DSN=... bash scripts/e2e/dispatch-capability-checks.sh
# DISPATCH_BIN and ISSUER_BIN replace this checkout's builds. BASE_BIN replaces the base
# build; otherwise BASE_COMMIT overrides the merge base of main and the checkout's commit.
# Needs Go, Python 3 and libpq; to build the base, also Git and tar. No container or
# credential is needed. The last line is the verdict.
set -eu

root=$(cd "$(dirname "$0")/../.." && pwd)

# shellcheck source-path=SCRIPTDIR source=lib/dispatch-live-test.sh
. "$root/scripts/e2e/lib/dispatch-live-test.sh"

dispatch_live_test 'dispatch capability checks' TestCapabilityChecksLive
