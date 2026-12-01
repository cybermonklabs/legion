#!/bin/bash
# Runs each planted fault through the Quint simulator on one module and reports whether the named
# property was refuted. Inputs (environment): DIR (the model directory), MODULE, SAMPLES, STEPS,
# CHECKS (lines "fault|property"). It copies the model into a scratch tree, applies one patch
# there, and never writes to DIR.
set -uo pipefail
scratch=$(mktemp -d)
mkdir -p "$scratch/tests/models/merge-window"
cp "$DIR"/*.qnt "$scratch/tests/models/merge-window/"
while IFS='|' read -r fault property; do
  [ -n "$fault" ] || continue
  cp "$DIR"/merge_window.qnt "$scratch/tests/models/merge-window/merge_window.qnt"
  if ! patch -p1 -s -d "$scratch" -i "$DIR/faults/$fault.patch" >/dev/null; then
    echo "$fault|$property|PATCH-FAILED|0"
    continue
  fi
  start=$(date +%s)
  out=$(cd "$scratch/tests/models/merge-window" && quint run merge_window_checks.qnt --main="$MODULE" \
    --backend=rust --n-threads=8 --seed=6540 --max-samples="$SAMPLES" --max-steps="$STEPS" \
    --invariant="$property" 2>&1)
  code=$?
  seconds=$(( $(date +%s) - start ))
  if [ "$code" -ne 0 ] && printf '%s' "$out" | grep -q '\[violation\]'; then
    echo "$fault|$property|CAUGHT|${seconds}s"
  elif printf '%s' "$out" | grep -q '\[ok\] No violation found'; then
    echo "$fault|$property|NOT-CAUGHT|${seconds}s"
  else
    echo "$fault|$property|ERROR|${seconds}s|$(printf '%s' "$out" | grep -iE 'error' | head -1)"
  fi
done <<< "$CHECKS"
echo "scratch=$scratch"
