#!/bin/bash
# usage: small.sh <dir> <command>: runs a command in packages/envoy at base in a Job of its own
set -u
d="$TMPDIR/up/$1"; shift; mkdir -p "$d"; cd "$d"
for i in 1 2 3 4; do
  "$LEGION_REMOTE_TEST" --ref "$(cat "$TMPDIR/up/base")" --out "$d/full.log" --class build-timing-c4d --request-limits --cpus 8 --mem 16Gi --sh "cd packages/envoy && $*" > "$d/out.log" 2>&1
  grep -q 'cannot get credentials' "$d/out.log" || break
done
tail -4 "$d/out.log" | cut -c1-300
