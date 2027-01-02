#!/bin/bash
# control.sh <subject> <label>... : a scratch commit that breaks the operation, on a scratch branch, and its run
cd /legion/scratch/tmp/i10462; s=$1; shift
H=$(cat x/hreads/$s.head); printf '%s\n' "$@" > x/hreads/c-$s
printf 'test(dispatch): red control of %s on Huma\n' $s > /tmp/hreads/mc-$s.txt
C=$(python3 x/hreads/amend.py clone1 $H $H x/hreads/$s-control.py /tmp/hreads/mc-$s.txt) || exit 1
echo "control $C of $H"; bash x/hreads/push.sh "$C" "INFRA-10462/$s-on-huma-control"
bash tools/runhead.sh $C INFRA-10462/$s-on-huma-control x/hreads/c-$s x/hreads/c-$s.log
