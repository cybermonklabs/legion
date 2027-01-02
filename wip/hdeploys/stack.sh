#!/bin/bash
# stack.sh <shared head> <tests head> : the tests-only commit carried onto the shared branch; a conflict takes the shared branch's file
H=/legion/scratch/tmp/i10462/f/hdeploys; cd /legion/scratch/tmp/i10462/clone1 || exit 1
M=$(git merge-base $1 $2) || exit 1
git merge-tree --write-tree --name-only --no-messages --merge-base=$M $1 $2 > /tmp/hdeploys-stack.out; r=$?; [ $r -gt 1 ] && exit $r
T=$(sed -n 1p /tmp/hdeploys-stack.out)
if [ $r = 1 ]; then
  export GIT_INDEX_FILE=/tmp/hdeploys-stack.$$; git read-tree $T || exit 1
  for f in $(sed 1d /tmp/hdeploys-stack.out); do echo "the shared branch's $f"; git update-index --cacheinfo 100644,$(git rev-parse $1:$f),$f || exit 1; done
  T=$(git write-tree); rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
fi
C=$(git commit-tree $T -p $1 -F $H/m-mount.txt) || exit 1
echo $C > $H/stack.head; echo "base $M stack $C"
