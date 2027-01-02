#!/bin/bash
# save.sh: the PR text, the contract, the state and my run scripts as one commit on WIP, pushed to INFRA-10462/wip-events
cd /legion/scratch/tmp/i10462/f/events; export GIT_INDEX_FILE=$PWD/save.index; G="git -C ../../clone1"
$G read-tree $(cat WIP)
add() { $G update-index --add --cacheinfo 100644,$($G hash-object -w "$1"),wip-events/$2; }
add $PWD/../../body/events.md body.events.md; add $PWD/../contracts/events.md contract.events.md; add $PWD/../lanes/events.state.md state.md
for f in breaks31.py breaks31.sh shrun.sh sbsrun.sh regenrun.sh regen.sh runs.sh heads.sh more.sh scratch.sh split.sh save.sh labels30 labels32 labels33 labels40 labels41 labels42 labels43 labels44 edit12.py edit13.py edit14.py land.sh joinup.sh quick.sh join.py stand.sh conflicts.stand conflicts.names chain.sh sbs11.read2 sbs11.report.md readreport2.py msg.stream msg.registry msg.op msg.check proven.tests.md proven.breaks.md WIP MOUNT BASE RUN sbs/events_side_by_side_test.go; do [ -f $f ] && add $PWD/$f $(basename $f); done
for f in ../../tools/bz.sh ../../tools/reds.py ../../tools/ce.py ../../tools/targets.py ../../tools/pick.py; do add $(realpath $f) $(basename $f); done
X=$($G commit-tree $($G write-tree) -p $(cat WIP) -m "scratch: the text and the run files of the events")
$G push -q -f https://github.com/cybermonklabs/legion $X:refs/heads/INFRA-10462/wip-events; echo "push $? $X"
