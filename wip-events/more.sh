#!/bin/bash
# more.sh <n>: the comparison of the scratch head of RUN with BASE
cd /legion/scratch/tmp/i10462/f/events; X=$(cat RUN)
PGMEM=40Gi ./shrun.sh $X sbsrun.sh sbs$1 > sbs$1.res 2>&1; cut -c1-500 sbs$1.res | grep -v 'EV l '
