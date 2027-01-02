#!/usr/bin/env bash
# go21.sh <group> <full head>
cd "$TMPDIR/t2"; export PLANT_HEAD=$2 CASES=$TMPDIR/t2/work/cases24$1.txz
C="$(ls work/up24$1/patches | sed 's/\.patch$//' | tr '\n' ' ')"
work/start19.sh "$TMPDIR/t2/cases24$1-${2:0:8}.log" 'python3 -I /work/tmp/run_cases.py /work/tmp/patches '"$C" > /dev/null
sed 's/\x1b\[[0-9;]*m//g' "cases24$1-${2:0:8}.log" | grep -aE '^## (head|cases)|NOT AS|^## [a-z_]+ \||ci selects|selector exit' | cut -c1-200
