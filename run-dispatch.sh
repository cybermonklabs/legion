#!/usr/bin/env bash
# usage: run-dispatch.sh <full pushed commit> <name for the log>
set -u
D=$(cd "$(dirname "$0")" && pwd)/dispatch; O=${OUT:-$PWD}; C=$1; N=$2
ZT=$(gzip -c "$D/zt_values_test.go.txt" | base64 -w0)
"$LEGION_REMOTE_TEST" --ref "$C" --out "$O/$N.log" --cpus "${CPUS:-32}" --mem "${MEM:-32Gi}" --sh "ZT='$ZT'
$(cat "$D/cases.sh")" > "$O/$N.out" 2>&1; echo "rc $?"
