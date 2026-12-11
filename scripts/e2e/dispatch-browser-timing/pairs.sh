#!/usr/bin/env bash
# The selection-cost timing's 12 alternating pairs. For pair p and mode index i (0 Mod+A, 1 caret)
# the two builds run in the order (base, fixed) when p + i is even, else (fixed, base), so neither
# build always runs first. Each pair writes pairs-<p>.json.
# A pair in which a case recorded no reading (a failed case) runs again whole, at most three
# attempts; each failed attempt stays as pairs-<p>.attempt<n>.json.
set -u
: "${T:?T is the run directory job-browser.sh makes}"
cd "$T" || exit 1
modes=("S select-all 1804\$" "S caret 1804\$")
for p in $(seq 0 11); do
  for attempt in 1 2 3; do
    rm -f "pairs-$p.json"
    for i in 0 1; do
      if [ $(((p + i) % 2)) -eq 0 ]; then sides="base fixed"; else sides="fixed base"; fi
      for s in $sides; do
        echo "pair=$p attempt=$attempt mode=$i side=$s start=$(date -u +%FT%TZ)"
        timeout 600 bun run-case.mjs "pairs-$p.json" "$s" selection-in-view-cost.e2e.ts "${modes[$i]}" ||
          echo "CASE FAILED pair=$p mode=$i side=$s"
      done
    done
    if [ -f "pairs-$p.json" ] && [ "$(jq length "pairs-$p.json")" = 4 ] &&
      [ "$(jq '[.[] | select(.exit != 0)] | length' "pairs-$p.json")" = 0 ]; then
      break
    fi
    # The third attempt stays as pairs-<p>.json, so its readings and failures reach the analysis.
    [ "$attempt" -lt 3 ] || break
    echo "pair=$p attempt=$attempt incomplete; running the pair again whole"
    [ -f "pairs-$p.json" ] && mv "pairs-$p.json" "pairs-$p.attempt$attempt.json"
  done
done
echo "pairs done $(date -u +%FT%TZ)"
