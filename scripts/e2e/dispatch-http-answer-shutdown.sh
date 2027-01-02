#!/usr/bin/env bash
set -euo pipefail
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
: "${LEGION_TEST_PG_DSN:?Set LEGION_TEST_PG_DSN to the isolated test PostgreSQL server}"
DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN exec go -C "$root/packages/envoy" test -count=1 \
  -run '^TestSIGTERMWithBlockedWholeAnswerDrainsBeforeStopGrace$' ./cmd/dispatchd
