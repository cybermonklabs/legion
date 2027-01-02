#!/usr/bin/env bash
# usage: run-daemon.sh <daemon-filter|daemon-two-builds> <full pushed commit> <name for the log>
set -u
D=$(cd "$(dirname "$0")" && pwd)/$1; O=${OUT:-$PWD}; C=$2; N=$3
T=$(mktemp -d); for f in "$D"/*_test.go.txt; do cp "$f" "$T/$(basename "$f" .txt)"; done
ZT=$(tar cz -C "$T" $(ls "$T") | base64 -w0); rm -r "$T"
"$LEGION_REMOTE_TEST" --ref "$C" --out "$O/$N.log" --cpus "${CPUS:-32}" --mem "${MEM:-32Gi}" --sh "ZT='$ZT'
$(cat "$D/cases.sh")" > "$O/$N.out" 2>&1; echo "rc $?"
