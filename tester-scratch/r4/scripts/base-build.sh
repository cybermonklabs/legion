#!/usr/bin/env bash
# The base's Dispatch build for the two-build roll: main 59eefbc5, the merge base at the head, built as the two-build tests build it.
set -uo pipefail
T=/legion/scratch/tmp/infra9586-tester; F=$T/fullclone; W=/legion/workspaces/cybermonklabs/legion/infra-9586
BASE=${1:-59eefbc559464a5cf549724df2c9c907b5c99e5a}
git -C $F fetch -q "$(git -C $W remote get-url origin)" 'refs/tags/legion-envoy-v30.11.0:refs/tags/legion-envoy-v30.11.0' || exit 1
OUT=$T/base-${BASE:0:8}
mkdir -p $OUT
start=$SECONDS
bash $F/packages/envoy/scripts/build-dispatch-build.sh --commit $BASE --out $OUT
echo "base build exit=$? secs=$((SECONDS-start)) $(cat $OUT/COMMIT 2>/dev/null)"
du -sh $OUT 2>/dev/null
