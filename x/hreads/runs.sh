#!/bin/bash
# runs.sh <head file> <branch> <prefix> <labels>...: one cluster run for each labels file, all at the same time; each report goes to /tmp/hreads/<prefix>-<labels>.txt
cd /legion/scratch/tmp/i10462; H=$(tail -1 $1); B=$2; X=$3; shift 3
for L in "$@"; do ( bash tools/runhead.sh $H $B x/hreads/$L x/hreads/$X-$L.log > /tmp/hreads/$X-$L.txt 2>&1; echo "== $X $L: $(grep -a '^Executed' /tmp/hreads/$X-$L.txt | tail -1)" ) & sleep 2; done; wait
