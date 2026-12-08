#!/usr/bin/env bash
# Real Dispatch reader/candidate-writer and whole-daemon size-only registration proof.
# The caller supplies the ordinary reader and overlay-built candidate-writer Dispatch binaries
# (LEGION_E2E_SIZE_READER_BINARY and LEGION_E2E_SIZE_WRITER_BINARY), writable TMPDIR, and a
# disposable loopback PostgreSQL with pgvector and create/drop permissions (LEGION_TEST_PG_DSN).
# The shared wrapper requires go, awk, python3 and libpq. It uses a native nats-server from
# LEGION_E2E_NATS_BIN or installs its pinned version. Whole-daemon boot also needs git and jj 0.38
# or later. This script never builds a writer or changes a production setting.
# The driver raises only its disposable store to the writer's staged version.
# See docs/plan-task-size.md for binary build commands, prerequisites and observations.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
: "${TMPDIR:?set TMPDIR to a scratch directory for this run}"
: "${LEGION_E2E_SIZE_READER_BINARY:?name the ordinary reader Dispatch executable}"
: "${LEGION_E2E_SIZE_WRITER_BINARY:?name the candidate-writer Dispatch executable}"
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'plan task size' plan-task-size TestPlanTaskSizeLive \
  "${PLAN_TASK_SIZE_EVIDENCE_DIR:-}" 20m "${LEGION_E2E_SIZE_DRIVER:-}"
