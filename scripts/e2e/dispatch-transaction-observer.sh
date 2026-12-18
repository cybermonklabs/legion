#!/usr/bin/env bash
# The real-process proof of Dispatch's transaction log: the logger in a real envoy-dispatch,
# on real PostgreSQL connections as a login that is no superuser, and the actual reader,
# `envoy-dispatch long-transactions`, over the process's own stderr log and over the captured
# Cloud Logging export with that log's lines in it. It runs TestTransactionObserverLive of
# packages/envoy/cmd/dispatch/transaction_observer_e2e_test.go (build tag e2e), which drives a
# controlled transaction on every way and every source of connections the transaction inventory
# names through the authenticated test hook POST /api/v1/transactions/_test/fixture, and runs each
# negative control against the logs of those running transactions. Each case and each control is
# one subtest, named after it; scripts/e2e/docs/dispatch-transaction-observer.md maps them.
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [DISPATCH_BIN=<envoy-dispatch>] [TRANSACTION_OBSERVER_EVIDENCE_DIR=<directory>] \
#     bash scripts/e2e/dispatch-transaction-observer.sh
#
# LEGION_TEST_PG_DSN is required and must name a loopback host (lib/loopback-dsn.sh), as a login
# that may create a login and a database, with pgvector available: the test makes a login of its
# own, an empty database that login owns with the vector and btree_gin extensions, starts the
# process as that login, which migrates the database at boot, and drops both when it ends. The
# server must allow production's pool sizes for each process (CI's, with max_connections=1030):
# the fixtures run side by side, and a scaled pool would make them wait for connections.
# DISPATCH_BIN names the envoy-dispatch that serves and reads; unset, the script builds
# ./cmd/dispatch from this checkout.
# TRANSACTION_OBSERVER_EVIDENCE_DIR, where set, keeps the process's log, its Cloud Logging export,
# every reading of the reader and go test's output; unset, they stay in the work directory.
#
# Needs go and python3 (lib/loopback-dsn.py); it starts no container. The work directory, under
# TMPDIR, holds the binary, the tests' temporary files and, without an evidence directory, the
# evidence: removed when the run passes, kept without the binary and printed when it fails. The
# last line is the verdict, read from the test's own `--- PASS`, `--- FAIL` and `--- SKIP` lines
# and never from go test's exit status alone: PASS names how many subtests passed, FAIL names every
# subtest that failed or was skipped.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-transaction-proof.sh disable=SC1091 # followed under shellcheck -x
. "$root/scripts/e2e/lib/dispatch-transaction-proof.sh"
dispatch_transaction_proof "$root" TestTransactionObserverLive "${TRANSACTION_OBSERVER_EVIDENCE_DIR:-}" \
  TRANSACTION_OBSERVER_E2E "dispatch transaction observer e2e" dispatch-transaction-observer
