#!/usr/bin/env bash
mkdir -p "$WORK"
same=(--toolchain "$TOOLCHAIN" --engine "$ENGINE" --plugin "$PLUGIN")
python3 mine.py std "${same[@]}" --work "$WORK/std" module-and-back >"$RESULTS/mine-std.log" 2>&1 &
python3 mine.py path "${same[@]}" --work "$WORK/path" >"$RESULTS/mine-path.log" 2>&1 &
wait
for f in "$RESULTS"/mine-*.log; do echo "######## ${f##*/}"; cut -c1-1500 "$f"; done
exit 0
