#!/bin/bash
# usage: bz.sh <ref> <labels file> <log>
cd $TMPDIR/i10462/gh
export LEGION_REMOTE_TEST_MIRROR=/tmp/lrt-infra-10462/legion.git
"$LEGION_REMOTE_TEST" --ref $1 --out $3 $(sed 's/^/--bazel /' $2) 2>&1 | grep -E 'FAILED|TIMEOUT|NO STATUS|FLAKY|Executed|exit|refus|usage:' | cut -c1-300
