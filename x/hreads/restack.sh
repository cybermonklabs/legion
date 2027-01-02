#!/bin/bash
# restack.sh <old base> <new base> <old head> <edits.py> <message> <branch> <head file>: the change old base..old head on new base, with edits, pushed
cd /legion/scratch/tmp/i10462
git -C clone1 merge-tree --write-tree --merge-base=$1 $2 $3 > /tmp/hreads/merge.$$ 2>&1; echo "merge $?"; cat /tmp/hreads/merge.$$ | head -20
T=$(head -1 /tmp/hreads/merge.$$)
H=$(python3 x/hreads/amend.py clone1 $T $2 $4 $5) || exit 1
echo $H > $7; echo "head $H"
git -C clone1 diff --stat=130 $2 $H | cat
L=$(for f in $(sed -n 's/^CONFLICT (content): Merge conflict in //p' /tmp/hreads/merge.$$); do git -C clone1 cat-file -p "$H:$f" | grep -q '^<<<<<<< \|^>>>>>>> ' && echo "$f"; done)
[ -z "$L" ] || { echo "REFUSED: conflict markers are left in $L"; exit 1; }
bash x/hreads/push.sh "$H" "$6"
