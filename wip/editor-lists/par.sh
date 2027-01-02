#!/bin/bash
# par.sh <out> <seed from> <seed to> <count> <src>...: three at a time
out=$1 a=$2 b=$3 n=$4; shift 4; mkdir -p $out
seq $a $b | xargs -P 3 -I{} bash -c "bun $TMPDIR/el/s/many.ts $TMPDIR/el/tree/packages {} $n $* > $out/{}.txt 2> $out/{}.err"
cat $out/*.txt | python3 $TMPDIR/el/s/summany.py
