#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
payload="$root/zz-servers-join"
export DISPATCH_TEST_DATABASE_URL=${DISPATCH_TEST_DATABASE_URL:-${LEGION_TEST_PG_DSN:-}}
[[ -n $DISPATCH_TEST_DATABASE_URL ]]
mkdir -p /work/out/servers-join
python3 "$payload/run.py"
python3 "$payload/counter.py"
