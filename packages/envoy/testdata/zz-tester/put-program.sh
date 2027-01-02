#!/bin/bash
# put-program.sh <branch suffix>: commits the test of the real extension on main's commit and pushes the branch
set -e; B=/legion/scratch/tmp/t3/batch; R=/legion/workspaces/cybermonklabs/legion/infra-8537; H=f414c9ea5bf7c5e466f62c8e028c04fd4fd80602; F=packages/pi-envoy/src/zz-move-in-a-turn.test.ts
export GIT_INDEX_FILE=$B/put/p.index; rm -f $GIT_INDEX_FILE; git -C $R read-tree $H
git -C $R update-index --add --cacheinfo 100644,$(git -C $R hash-object -w $B/src/$F),$F
T=$(git -C $R write-tree); unset GIT_INDEX_FILE
C=$(git -C $R commit-tree $T -p $H -m "test(pi-envoy): scratch look at the program in a move (INFRA-8537)"); echo $C > $B/put/$1.sha; echo "$C"
git -C $R push -q origin +$C:refs/heads/scratch/INFRA-8537-$1 2>&1 | grep -v '^remote:' || true
