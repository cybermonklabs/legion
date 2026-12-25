#!/usr/bin/env bash
# Simulates mark_copy from each focused start of mark_copy_focus.qnt, one quint process at a time, with every hold
# invariant of mark_copy's allInvariants named and its witnesses reported; prints one summary line per start and keeps
# each output and each violation's ITF trace.
# Usage: focuscopy.sh <model dir> <out dir> <first seed> <samples> <steps> [init...]   (all starts by default)
# Needs QUINT (the pinned binary) and QUINT_HOME in the environment.
set -u
dir=$1 out=$2 seed=$3 samples=$4 steps=$5
shift 5
tools=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
mkdir -p "$out"
mapfile -t inv < <(python3 "$tools/lists5a.py" invariants "$dir/mark_copy.qnt")
mapfile -t wit < <(python3 "$tools/lists5a.py" witnesses "$dir/mark_copy.qnt")
inits=("$@")
((${#inits[@]} == 0)) && mapfile -t inits < <(grep -o -E '^  action init[A-Za-z]+' "$dir/mark_copy_focus.qnt" | cut -c10-)
worst=0
for init in "${inits[@]}"; do
  label=focus-$init
  (cd "$dir" && "$QUINT" run mark_copy_focus.qnt --main mark_copy_focus --init "$init" --step step \
    --invariants "${inv[@]}" --witnesses "${wit[@]}" --max-samples "$samples" --max-steps "$steps" --seed "$seed" \
    --out-itf "$out/$label.itf.json") >"$out/$label.out" 2>&1
  status=$?
  ((status > worst)) && worst=$status
  ((status == 0)) && rm -f "$out/$label.itf.json"
  failed=$(grep -o -E '❌ [A-Za-z]+' "$out/$label.out" | cut -c5- | tr '\n' ' ')
  seen=$(grep -E 'was observed in [1-9]' "$out/$label.out" | sed -E 's/ was observed in ([0-9]+) trace.*/:\1/' | tr '\n' ' ')
  printf 'focus %s seed=%s samples=%s steps=%s exit=%s %s| reached: %s\n' "$init" "$seed" "$samples" "$steps" "$status" \
    "${failed:+FAILED $failed}" "$seen"
  seed=$((seed + 1))
done
exit "$worst"
