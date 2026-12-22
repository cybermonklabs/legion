#!/usr/bin/env bash
# The live proof that composed applies of two issue trees of one project overlap and two issues of
# one tree do not: the whole daemon over a scratch Dispatch this checkout builds, a nats-server of
# the run's own and the PostgreSQL LEGION_TEST_PG_DSN names, driven by
# packages/daemon/internal/daemon/composed_trees_live_test.go (built with `-tags e2e`), which reads
# the composed-apply peak while one apply is held inside its transaction.
# scripts/e2e/docs/composed-trees.md says what each check holds and how to run it.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'composed trees' composed-trees TestComposedAppliesOfTwoTreesOfOneProjectOverlapLive \
  "${COMPOSED_TREES_EVIDENCE_DIR:-}" 20m
