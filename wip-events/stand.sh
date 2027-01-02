#!/bin/bash
# stand.sh <clean head> <its base>: a stand-in of the group's tree (or of the ref in ON, such as main) with #23250 (its join on a group, or the ref in ASOF), and the conflicted tree of the clean head on it.
# Writes STAND (a commit) and JOINED (a commit whose files hold the conflict marks), and conflicts.stand.
cd /legion/scratch/tmp/i10462/clone1; O=../f/events; U=https://github.com/cybermonklabs/legion
git fetch -q --no-tags $U +${ASOF:-INFRA-10462/scratch-asof-on-group}:refs/scratch/pr23250 +${ON:-refs/train/check/g0102-5b}:refs/scratch/main || { echo "the fetch failed"; exit 1; }
c() { git -c user.name=x -c user.email=x@x commit-tree "$@"; }
S=$(git rev-parse refs/scratch/main)
for p in pr23250; do
  h=$(git rev-parse refs/scratch/$p)
  if git merge-base --is-ancestor $h $S; then echo "$p is on main"; continue; fi
  R=$(git merge-tree --write-tree --name-only ${ASOFBASE:+--merge-base=$ASOFBASE} $S $h); e=$?; echo "$S + $p $h: $e"; [ $e = 0 ] || { echo "$R" | sed -n '2,20p'; echo "the stand-in has conflicts: no STAND written"; exit 1; }
  S=$(c $(echo "$R" | head -1) -p $S -p $h -m "stand-in: $p")
done
echo $S > $O/STAND
R=$(git merge-tree --write-tree --name-only --merge-base=$2 $S $1); echo "stand $S + mine $1: $?"; echo "$R" | grep -a CONFLICT | cut -c1-260
J=$(c $(echo "$R" | head -1) -p $S -m "joined, with conflict marks"); echo $J > $O/JOINED; echo "joined $J"
git diff --name-only -G'^(<<<<<<<|>>>>>>>) ' $S $J > $O/conflicts.names; : > $O/conflicts.stand
while read -r f; do echo "##### $f"; git show "$J:$f" | awk '/^<<<<<<< /{p=1} p{print NR": "$0} /^>>>>>>> /{p=0; print "-----"}'; done < $O/conflicts.names > $O/conflicts.stand
cat $O/conflicts.names; date -u +%H:%MZ
