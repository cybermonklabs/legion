#!/bin/bash
# usage: start.sh <dir> <minutes> [script]: a Job that runs each new commit of infra-8402/uploads-real
d="$TMPDIR/up/$1"; mkdir -p "$d"; cd "$d"; : > full.log
for i in 1 2 3 4 5; do
  "$LEGION_REMOTE_TEST" --ref "$(cat "$TMPDIR/up/base")" --out "$d/full.log" --class build-timing-c4d --request-limits --cpus 8 --mem 16Gi --sh "bash packages/envoy/internal/dispatch/docupload/scratch_engine/follow.sh infra-8402/uploads-real $2 $3" > "$d/out.log" 2>&1
  grep -q 'cannot get credentials' "$d/out.log" || break
done
tail -3 "$d/out.log" | cut -c1-300
