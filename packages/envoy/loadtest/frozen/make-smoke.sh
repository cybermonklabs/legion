#!/usr/bin/env bash
# make-smoke.sh < manifest.jsonl > smoke.jsonl: the smoke at the final head, one Job of each kind of
# the frozen set at full length (the architect's selection), each part line kept whole and marked
# not_a_reading. The parts are chosen by rule from each line's check and render fields, so the
# selection follows the manifest as it changes:
#   step1             every part;
#   c-limits          one part per distinct render line (one Job per phase script);
#   c-shaped          for each role, the part with the smallest est_secs (the first on a tie);
#   c-page            every untimed part (the shard row, control 7's query), and the timed queue
#                     line with the smallest est_secs whose plan holds a pair (its preamble in
#                     CPAGE_DIR, the one render/cpage.sh renders from);
#   c-write, c-lag    every part;
#   c-v1-same         every part (the #6916 pair, its one Job).
# A part of any other check stops it, so a check added to the manifest is never dropped unseen.
set -euo pipefail
cpage_dir=${CPAGE_DIR:-$(cd "$(dirname "$0")" && pwd)/inputs/step2-m9/page}
manifest=$(jq -c -s 'to_entries | map(.value + {line: .key})')
others=$(jq -r '[.[].check | select(IN("step1", "c-limits", "c-shaped", "c-page", "c-write", "c-lag", "c-v1-same") | not)] | unique | join(" ")' <<< "$manifest")
[ -z "$others" ] || { echo "make-smoke.sh: no smoke rule for check $others" >&2; exit 1; }
# The c-page timed lines whose plan holds a pair line, by part id.
paired=$(jq -r '.[] | select(.check == "c-page" and .timed) | "\(.id)\t\(.render)"' <<< "$manifest" | while IFS=$'\t' read -r id render; do
  line=${render##* }
  if grep -q '^pair|' "$cpage_dir/fz-M9-$line.pre" 2> /dev/null; then echo "$id"; fi
done | jq -R . | jq -s .)
[ "$paired" != "[]" ] || ! jq -e 'any(.[]; .check == "c-page" and .timed)' <<< "$manifest" > /dev/null ||
  { echo "make-smoke.sh: no timed c-page line holds a pair in $cpage_dir" >&2; exit 1; }
jq -c --argjson paired "$paired" '
  def first_by_est: sort_by(.est_secs, .line) | .[0];
  [ (.[] | select(.check == "step1" or .check == "c-write" or .check == "c-lag" or .check == "c-v1-same")),
    (map(select(.check == "c-limits")) | group_by(.render) | map(min_by(.line)) | .[]),
    (map(select(.check == "c-shaped")) | group_by(.role) | map(first_by_est) | .[]),
    (.[] | select(.check == "c-page" and (.timed | not))),
    (map(select(.check == "c-page" and .timed and (.id as $i | $paired | index($i)))) | if length > 0 then first_by_est else empty end)
  ] | sort_by(.line) | .[] | del(.line) + {not_a_reading: true}' <<< "$manifest"
