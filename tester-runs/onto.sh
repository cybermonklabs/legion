#!/bin/bash
# onto.sh <tag> <release commit> <branch suffix>: put the test of the clone's HEAD on a release and push it
cd /legion/scratch/tmp/tester/own
S=$(git rev-parse HEAD); M=c1d2d269b0fa57a1839cfab59a11538497d813ff
T=$(git merge-tree --write-tree --merge-base=$M $2 $S) || { echo conflict; exit 1; }
C=$(git commit-tree "$(echo "$T" | head -1)" -p $2 -m "INFRA-10514: scratch, the fill test on $1 (not for merge)")
timeout 200 git push -f https://github.com/cybermonklabs/legion $C:refs/heads/scratch/INFRA-10514-tester-fill-$3 2>&1 | tail -1
echo $C > /legion/scratch/tmp/tester/runs/ref$1; echo "$1 $C"
