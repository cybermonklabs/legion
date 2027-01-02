#!/bin/bash
# runs.sh <n>: (with H=WIPJ the joined head, pushed to events-run alone) pushes the clean head of WIP and its scratch commit, then the runs of round <n> beside each other
cd /legion/scratch/tmp/i10462/c-humaev
S=$(cat ../f/events/${H:-WIP}); X=$(bash ../f/events/scratch.sh $S); echo $X > ../f/events/RUN
git push -q -f https://github.com/cybermonklabs/legion $([ -n "$H" ] || echo $S:refs/heads/INFRA-10462/events) $X:refs/heads/INFRA-10462/events-run; echo "push $? head $S run $X"
cd ../f/events
./regenrun.sh $X regen$1 > regen$1.res 2>&1 &
./shrun.sh $X breaks31.sh mine$1 "BREAKS=\"$BRK\" KIT=1" > mine$1.res 2>&1 &
wait
cat regen$1.res; echo ======; cat mine$1.res
