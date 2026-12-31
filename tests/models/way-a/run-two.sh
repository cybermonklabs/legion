#!/usr/bin/env bash
export TRACE=2500 RUNNER_TEMP=${TMPDIR:-/work/tmp} WORKERS=8 HEAP=24g LIMIT=6000 ONLY=$2 FILE=$(cd -- "$(dirname -- "$0")" && pwd)/way_a.two-slices-v5m4.qnt
exec bash "$(dirname -- "$0")/run-two-slices.sh" "$1"
