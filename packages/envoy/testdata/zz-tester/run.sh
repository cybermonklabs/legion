#!/bin/bash
# run.sh <run name> <commit> <target part>... : runs the Bazel targets in one pod of the cluster and prints their RESULT lines
export LEGION_REMOTE_TEST_MIRROR=/legion/scratch/tmp/t3/mirror/legion.git
B=/legion/scratch/tmp/t3/batch; N=$1 C=$2; shift 2; cd $B/runs; A=()
for t in "$@"; do A+=(--bazel "//packages/envoy/cmd/cipherd:cipherd_zz_${t}_test"); done
"$LEGION_REMOTE_TEST" --ref "$C" "${A[@]}" --out "$B/runs/$N.log" >"$N.out" 2>&1; echo "exit $?" >>"$N.out"
cd $B; bash put/read.sh "$N" 300 >/dev/null 2>&1
put/lines.sh "$N" | grep -vE 'registration of another session|: in a transaction' | head -${LINES_MAX:-170}
