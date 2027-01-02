#!/bin/bash
# runs.sh <commit> <prefix> <label file prefix> <n>...: one Bazel run for each label file scr/<label file prefix><n>.txt, named <prefix><n>, beside each other; prints the rows
export LEGION_REMOTE_TEST_OWN_ACCOUNT=1; cd /legion/scratch/tmp; K=$1; P=$2; F=$3; shift 3
for n in "$@"; do ( bash s3b-bazel.sh "$K" "scr/$F$n.txt" "$P$n" >/dev/null 2>&1 ) & sleep 12; done; wait
for n in "$@"; do echo "== $P$n"; tr '\r' '\n' < "remote-$P$n.full" | grep -aE "^//.*(FAILED|TIMEOUT|PASSED|NO STATUS)|^Executed|type-checking error" | sort -u | cut -c1-200; done
