#!/bin/bash
# rebase.sh <new base> <old parent> <old head> <message> [extra patch] : the change of old parent..old head as one commit on <new base>
H=/legion/scratch/tmp/i10462/f/hdeploys; cd /legion/scratch/tmp/i10462/clone1 || exit 1
T=$(mktemp -d /tmp/hdeploys-rebase.XXXX); export GIT_INDEX_FILE=$T/index
git read-tree $1 || exit 1
git diff --binary --no-renames --full-index $2 $3 > $T/own.patch
git apply --cached $T/own.patch || { echo "does not apply; kept $T"; exit 1; }
[ -n "${5:-}" ] && { git apply --cached $5 || exit 1; }
N=$(git commit-tree $(git write-tree) -p $1 -F $4) && echo "new $N"; echo $N > $H/rebased.head; rm -rf $T
