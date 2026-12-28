#!/usr/bin/env bash
# real.sh <main> [<scratch branch>]: the merge of #11323 with <main>, by the first rehearsal that fits it.
# A rehearsal fits when git merges it with no conflict and no line of #11323 differs from it.
set -uo pipefail
B=$(cd "$(dirname "$0")" && pwd); MAIN=$1; BRANCH=${2:-}
export FIRST=${FIRST:-guard}
while read -r name r base; do
  out=$B/gm/real-$name.txt
  if bash "$B/land.sh" "$MAIN" "$r" "$base" > "$out" 2>&1 && grep -q "to be read: 0$" "$out"; then
    c=$(sed -n 's/^merge  *\([0-9a-f]\{40\}\) .*/\1/p' "$out"); echo "FITS: rehearsal $name ($r)"; echo "MERGE $c"
    sed -n '/^main /p; /^  #/p; /left out/p; /repaired/p; /^merge /p; /^== [0-9]/,/^== commits/p' "$out" | grep -v '^== commits' | cut -c1-150
    if [ -n "$BRANCH" ]; then timeout 120 git push -q -f origin "$c:refs/heads/$BRANCH" && echo "PUSHED $BRANCH"; fi
    exit 0
  fi
  echo "no: $name: $(grep -E 'STOP|CONFLICT|to be read' "$out" | head -n 3 | tr '\n' ' ' | cut -c1-220)"
done < "$B/rehearsals.txt"
echo "NO REHEARSAL FITS"; exit 1
