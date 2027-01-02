#!/usr/bin/env bash
# build.sh <ref> [<older ref>]: builds both on the build cluster and unpacks them as $RIG/builds/<12 characters of ref>. Needs LEGION_REMOTE_TEST.
set -euo pipefail
K=$(cd "$(dirname "$0")" && pwd) RIG=${RIG:-$TMPDIR/rig-10519} ref=$1 older=${2:-aa881450abce7e482aaa936ea63b1462a85ec31d}
d=$RIG/builds/${ref:0:12}; mkdir -p "$d"
"$LEGION_REMOTE_TEST" --ref "$ref" --second-ref "$older" --cpus 12 --mem 24Gi --artifacts /work/stackout --title "build of ${ref:0:12} for a test rig" --out "$d/build.log" --sh "$(cat "$K/build-in-job.sh")" >"$d/build.run" 2>&1
gcloud storage cp "$(grep -ohE 'gs://[^ ]*artifacts.tar.gz' "$d/build.log" "$d/build.run" | sort -u | head -1)" "$d/a.tgz"
tar -xzf "$d/a.tgz" -C "$d"; rm "$d/a.tgz"
(cd "$d/stackout" && grep -E '^[0-9a-f]{64}  (bin|previous)/dispatch$' "$d/build.log" | sha256sum -c)
[ -e "$RIG/builds/current" ] || ln -s "${ref:0:12}" "$RIG/builds/current"
