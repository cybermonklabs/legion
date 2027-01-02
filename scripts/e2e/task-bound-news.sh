#!/usr/bin/env bash
# The live proof of INFRA-10393: a worker whose claim holds an active task binding hears an approved design's news
# only through the task path, and a held start sent again after a restart credits no old news once confirmed.
# Runs TestATaskBoundWorkersNewsGoesOnlyThroughTheTaskPathLive as approved-version-news.sh runs part one, through
# lib/live-daemon-proof.sh: its own nats-server, the daemon's e2e driver built from this checkout, and the PostgreSQL
# LEGION_TEST_PG_DSN names (loopback).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
export LEGION_TEST_PG_DSN="${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}"
check_jj
export LEGION_E2E_REPO_ROOT=$root
live_daemon_proof 'task-bound worker news' task-bound-news TestATaskBoundWorkersNewsGoesOnlyThroughTheTaskPathLive \
  "${TASK_BOUND_NEWS_EVIDENCE_DIR:-}" 20m
