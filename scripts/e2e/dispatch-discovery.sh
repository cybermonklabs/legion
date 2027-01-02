#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
base=3660b2f9aabaaa0a6d242e0d0c44bf395c94dcc2

case "${1:-}:$#" in
  :0) ;;
  --control:1) export LEGION_E2E_DISCOVERY_CONTROL_ONLY=1 ;;
  --burst:1) export LEGION_E2E_DISCOVERY_BURST=1 ;;
  --help:1)
    printf '%s\n' 'Usage: LEGION_TEST_PG_DSN=<loopback PostgreSQL DSN> bash scripts/e2e/dispatch-discovery.sh [--control | --burst]' \
      'Use --control to prove the pinned old Dispatch acknowledges state while issue detail shows Legion as unconfigured and the check-in route returns 404.' \
      'Use --burst to require 20 distinct later publications through the waiting cap while the HTTPS upload is held.' \
      'Set LEGION_E2E_DISCOVERY_EVIDENCE_DIR to keep the logs at a chosen path.' \
      'Set LEGION_E2E_DISCOVERY_BASE_DISPATCH to reuse an absolute path to the pinned old Dispatch build.'
    exit 0
    ;;
  *) echo 'usage: dispatch-discovery.sh [--control | --burst]' >&2; exit 2 ;;
esac

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_test_pg_dsn go git tar
export BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
export LEGION_E2E_REPO_ROOT="$root"
export GOMAXPROCS=2
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-p=1"

if [ -z "${LEGION_E2E_DISCOVERY_BASE_DISPATCH:-}" ]; then
  base_dir=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-discovery-base.XXXXXXXX")
  trap 'rm -rf -- "$base_dir"' EXIT
  mkdir -p "$base_dir/tree"
  git -C "$root" archive "$base" | tar -xf - -C "$base_dir/tree"
  go -C "$base_dir/tree/packages/envoy" build -ldflags "-X main.buildCommit=$base" -o "$base_dir/dispatch" ./cmd/dispatch
  export LEGION_E2E_DISCOVERY_BASE_DISPATCH="$base_dir/dispatch"
fi
case "$LEGION_E2E_DISCOVERY_BASE_DISPATCH" in
  /*) ;;
  *) refuse 'LEGION_E2E_DISCOVERY_BASE_DISPATCH must be absolute' ;;
esac
go version -m "$LEGION_E2E_DISCOVERY_BASE_DISPATCH" | grep -F "=$base" >/dev/null ||
  refuse "the old Dispatch executable must identify the pinned revision $base"
printf 'Old Dispatch revision %s\n' "$base"
(
  live_daemon_proof 'Dispatch daemon HTTPS check-in and discovery' dispatch-discovery TestDispatchDiscoveryLive \
    "${LEGION_E2E_DISCOVERY_EVIDENCE_DIR:-}" 20m
)
