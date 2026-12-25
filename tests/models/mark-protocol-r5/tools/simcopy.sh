#!/usr/bin/env bash
# Simulates mark_copy.qnt (or a patched copy) with every hold invariant of its allInvariants named, so a violation
# names the invariant, and reports its witnesses; writes the ITF trace of a violation and a one-line summary.
# Usage: simcopy.sh <model dir> <label> <seed> <samples> <steps> [out dir]
# Needs QUINT (the pinned binary) and QUINT_HOME in the environment.
set -u
dir=$1 label=$2 seed=$3 samples=$4 steps=$5 out=${6:-$PWD}
tools=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
mkdir -p "$out"
mapfile -t inv < <(python3 "$tools/lists5a.py" invariants "$dir/mark_copy.qnt")
mapfile -t wit < <(python3 "$tools/lists5a.py" witnesses "$dir/mark_copy.qnt")
(cd "$dir" && "$QUINT" run mark_copy.qnt --invariants "${inv[@]}" --witnesses "${wit[@]}" --max-samples "$samples" \
  --max-steps "$steps" --seed "$seed" --out-itf "$out/$label.itf.json") >"$out/$label.out" 2>&1
status=$?
failed=$(grep -o -E '❌ [A-Za-z]+' "$out/$label.out" | cut -c5- | tr '\n' ' ')
verdict=$(grep -o -E '\[(ok|violation)\][^(]*' "$out/$label.out" | head -1)
printf '%s seed=%s samples=%s steps=%s exit=%s %s%s\n' "$label" "$seed" "$samples" "$steps" "$status" "$verdict" \
  "${failed:+failed: $failed}"
exit "$status"
