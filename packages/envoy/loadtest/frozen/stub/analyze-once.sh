#!/usr/bin/env bash
# analyze-once.sh: stub-test.sh's analyzer of part p2, which asks for one re-run of p2 (as a
# too-noisy set's kind would) the first time one of p2's Jobs ends, and nothing after.
set -euo pipefail
part=$(jq -r '.part_id // .id' "$END")
[ "$part" = p2 ] || { echo "no re-run: $part"; exit 0; }
[ -f "$REQUESTS/p2r.json" ] && { echo "no re-run: p2r asked already"; exit 0; }
here=$(cd "$(dirname "$0")" && pwd)
jq -n --arg r "bash $here/render.sh 14 Complete gcs" '{id: "p2r", of: "p2", reason: "stub: a set too noisy", check: "c-stub", part: "two again", chain_secs: 0, timed: true, render: $r, log: "gcs"}' > "$REQUESTS/p2r.json"
echo "re-run p2r asked"
