#!/usr/bin/env bash
# Needs one CASE argument naming a TestEngineContract subtest; Go, Git, Bun, awk
# and Python 3; LEGION_TEST_PG_DSN naming loopback PostgreSQL with the Dispatch
# extensions; network access to fetch the pinned listener and grants, or
# LIVE_RIG_PREBUILT. See scripts/e2e/docs/engine-contract.md.
set -euo pipefail

if [[ $# != 1 || ! $1 =~ ^[a-z0-9]+(-[a-z0-9]+)*$ ]]; then
  printf 'Usage: %s CASE\n' "${0##*/}" >&2
  exit 2
fi

root=$(cd "$(dirname "$0")/../../../.." && pwd)
# shellcheck source-path=SCRIPTDIR/../.. source=lib/subreaper.sh
. "$root/scripts/e2e/lib/subreaper.sh"
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR/../.. source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

live_rig_dispatch_case=$1
if [ "$1" = runtime-token ]; then
  live_rig_allow_case_skip=yes
fi
live_rig_proof "engine contract" engine-contract "^TestEngineContract$/^$1\$" "${ENGINE_CONTRACT_EVIDENCE_DIR:-}"
