#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
export LEGION_TEST_PG_DSN="${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}"
check_jj
export LEGION_E2E_REPO_ROOT=$root
live_daemon_proof 'task-bound worker news' task-bound-news TestATaskBoundWorkersNewsGoesOnlyThroughTheTaskPathLive \
  "${TASK_BOUND_NEWS_EVIDENCE_DIR:-}" 20m
