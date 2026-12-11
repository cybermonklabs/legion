#!/usr/bin/env bash
# Merge an outstanding base change in accepting after the reviewer's approval. The live daemon
# starts no new Legion round and tells the architect the merged head at its CI settlement.
# The proof then signs off, completes retro and reads the merger's task at that head.
# A conflict-resolving merge needs independent exact-head approval; repository-required reviews
# and checks still govern the merge.
# Run on Linux with go, git, jj, awk, python3 and a loopback LEGION_TEST_PG_DSN. The shared harness
# starts its own nats-server, boots the whole daemon and keeps its transcript and daemon log in
# CONFLICT_ACCEPTING_EVIDENCE_DIR (a fresh temporary directory by default). No agent or production
# credentials are needed; external services use the same stand-ins as conflict-merger.sh.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'conflict accepting' conflict-accepting TestAForwardMergeInAcceptingAsksNoReviewLive \
  "${CONFLICT_ACCEPTING_EVIDENCE_DIR:-}"
