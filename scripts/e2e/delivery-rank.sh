#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)

if [ "${LEGION_TEST_BUILD_BAZEL:-}" = 1 ]; then
  case "${1:-}:$#" in
    c-one-order-admission:1|c-dependencies-other-project:1|c-clients:1) ;;
    *) echo 'FAIL prerequisites: the Bazel target must name one live delivery-rank step' >&2; exit 2 ;;
  esac
  # shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
  . "$root/scripts/e2e/lib/loopback-dsn.sh"
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE
  db_host=''
  require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops databases there" ||
    { echo "FAIL prerequisites: $db_host" >&2; exit 2; }

  work=$(mktemp -d "${TEST_TMPDIR:?}/delivery-rank.XXXXXXXX")
  evidence=${TEST_UNDECLARED_OUTPUTS_DIR:-$work}
  mkdir -p "$evidence"
  export LEGION_E2E_CHECKOUT_ROOT="$root"
  export LEGION_E2E_NATS_URL="${LEGION_TEST_NATS_URLS:?}"
  export LEGION_E2E_DAEMON_LOG="$evidence/daemon.log"
  export DELIVERY_RANK_STEPS="$1" DELIVERY_RANK_ROLLBACK=0
  unset LEGION_E2E_REPO_ROOT LEGION_E2E_PREBUILT_ENVOY
  if [ "$1" = c-one-order-admission ]; then
    export DELIVERY_RANK_LEGION="${TEST_SRCDIR:?}/${DELIVERY_RANK_LEGION:?}"
  elif [ "$1" = c-clients ]; then
    export DELIVERY_RANK_CLIENT_DRIVER="${TEST_SRCDIR:?}/${DELIVERY_RANK_CLIENT_DRIVER:?}"
    export DELIVERY_RANK_CLI="${TEST_SRCDIR:?}/${DELIVERY_RANK_CLI:?}"
    export DELIVERY_RANK_CODEX_ROOT="$work/codex"
    mkdir -p "$DELIVERY_RANK_CODEX_ROOT"
    tar -xf "${TEST_SRCDIR:?}/${DELIVERY_RANK_CODEX_ARCHIVE:?}" -C "$DELIVERY_RANK_CODEX_ROOT" \
      dist/envoy-channel.js dist/dispatch.js
  fi

  export TMPDIR="$work"
  "${TEST_SRCDIR:?}/${LEGION_E2E_DRIVER:?}" -test.count=1 -test.v -test.run '^TestDeliveryRankLive$' 2>&1 |
    tee "$evidence/proof.log"
  grep -q "^    --- PASS: TestDeliveryRankLive/$1 (" "$evidence/proof.log" ||
    { echo "FAIL $1: no passing result for this step; see $evidence/proof.log" >&2; exit 1; }
  exit
fi

usage='usage: delivery-rank.sh [--rollback [--base-commit <rev>]]'
export LEGION_E2E_REPO_ROOT="$root"
export DELIVERY_RANK_BASE_COMMIT='' DELIVERY_RANK_ROLLBACK=0
if [ "${1:-}" = --rollback ]; then
  export DELIVERY_RANK_ROLLBACK=1
  shift
fi
if [ "$#" -ne 0 ]; then
  if [ "$#" -ne 2 ] || [ "$1" != --base-commit ] || [ -z "$2" ]; then
    echo "FAIL prerequisites: $usage" >&2
    echo 'delivery rank e2e: FAIL at prerequisites' >&2
    exit 2
  fi
  export DELIVERY_RANK_BASE_COMMIT="$2" DELIVERY_RANK_ROLLBACK=1
fi
export GOMAXPROCS=2
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-p=1"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'delivery rank' delivery-rank TestDeliveryRankLive "${DELIVERY_RANK_EVIDENCE_DIR:-}" 45m
