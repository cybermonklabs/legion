#!/usr/bin/env bash
# The local-stack drives of the negative control of the production check of Dispatch's long
# transactions: real envoy-dispatch processes, on real PostgreSQL connections as a login that is no
# superuser, hold transactions open on an R1 path (an edit's version insert), at a moved lock wait's
# site (a title change) and on a path of neither (a transaction fixture of the test hook), and the
# check's own programs judge each window: `envoy-dispatch serving-processes` over the window's
# export and rollout events, and the judge, `envoy-dispatch cause-paths --local`, which runs the
# reader, `envoy-dispatch long-transactions`. It runs TestCausePathsProductionControls of
# packages/envoy/cmd/dispatch/cause_paths_production_e2e_test.go (build tag e2e), each of whose
# subtests is one case of the check's negative control and fails unless the judge gives the verdict
# the check requires; scripts/e2e/docs/dispatch-cause-paths-production.md maps them.
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [DISPATCH_BIN=<envoy-dispatch>] [CAUSE_PATHS_EVIDENCE_DIR=<directory>] \
#     bash scripts/e2e/dispatch-cause-paths-production.sh
#
# LEGION_TEST_PG_DSN is required and must name a loopback host (lib/loopback-dsn.sh), as a login
# that may create a login and a database, with pgvector available: the test makes a login of its
# own, an empty database that login owns, starts two processes as that login, the first of which
# migrates the database at boot, and drops both when it ends. The server must allow production's
# pool sizes for two processes (CI's, with max_connections=1030).
# DISPATCH_BIN names the envoy-dispatch that serves, enumerates and judges; unset, the script builds
# ./cmd/dispatch from this checkout.
# CAUSE_PATHS_EVIDENCE_DIR, where set, keeps each window's export, rollout events, enumeration and
# the judge's reports in JSON and text, and go test's output; unset, they stay in the work
# directory.
#
# Needs go and python3 (lib/loopback-dsn.py); it starts no container. The work directory, under
# TMPDIR, holds the binary, the test's temporary files and, without an evidence directory, the
# evidence: removed when the run passes, kept without the binary and printed when it fails. The
# last line is the verdict, read from the test's own `--- PASS`, `--- FAIL` and `--- SKIP` lines
# and never from go test's exit status alone: PASS names how many subtests passed, FAIL names every
# subtest that failed or was skipped.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-transaction-proof.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/dispatch-transaction-proof.sh"
dispatch_transaction_proof "$root" TestCausePathsProductionControls "${CAUSE_PATHS_EVIDENCE_DIR:-}" \
  CAUSE_PATHS_E2E "dispatch cause paths production e2e" dispatch-cause-paths-production
