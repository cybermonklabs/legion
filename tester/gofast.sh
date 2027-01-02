#!/usr/bin/env bash
# gofast.sh <part: times|0|1> <full commit>
cd "$TMPDIR/t2"; export PLANT_HEAD=$2 CASES=$TMPDIR/t2/work/casesfast.txz
work/start19.sh "$TMPDIR/t2/fast-$1-${2:0:8}.log" 'python3 -I /work/tmp/run_cases.py /work/tmp '"$1" > "fast-$1.out" 2>&1; echo "exit $?"
sed 's/\x1b\[[0-9;]*m//g' "fast-$1-${2:0:8}.log" | tr -d '\r' | awk '/^## (break|whole)/{p=1} p' | cut -c1-360 | tail -170
