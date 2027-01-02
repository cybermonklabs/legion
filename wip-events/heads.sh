#!/bin/bash
# heads.sh <n> [<list>...]: the label lists at the clean head of WIP, beside each other
n=$1; shift; L=${*:-30 32 33 40 41 42 43 44}
cd /legion/scratch/tmp/i10462; S=$(cat f/events/${H:-WIP}); E=$PWD/f/events
for l in $L; do bash tools/bz.sh $S $E/labels$l $E/lab$l.$n.log > $E/lab$l.$n.res 2>&1 & done; wait
for l in $L; do echo "== labels$l at $S"; cat $E/lab$l.$n.res | tail -30; python3 tools/reds.py $E/lab$l.$n.log | cut -c1-400 | head -40; done
