#!/bin/bash
# control.sh <head> <branch> <file> <break script> : a commit that breaks the handler, pushed to <branch>-control
H=/legion/scratch/tmp/i10462/f/hdeploys; cd /legion/scratch/tmp/i10462/clone1 || exit 1
T=$(mktemp -d /tmp/hdeploys-control.XXXX); mkdir -p $T/w/$(dirname $3); git show $1:$3 > $T/w/$3
case $4 in *deploys*) python3 -I $4 $T/w;; *) python3 -I $4 $T/w/$3;; esac || exit 1
diff <(git show $1:$3) $T/w/$3
export GIT_INDEX_FILE=$T/index; git read-tree $1 && git update-index --add --cacheinfo 100644,$(git hash-object -w $T/w/$3),$3
C=$(printf 'control: the handler maps its input and its status wrongly\n\nOmp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369\nLegion-Role: implementer\n' | git commit-tree $(git write-tree) -p $1); echo "control $C"; echo $C > $H/$(basename $2).control
rm -rf $T; unset GIT_INDEX_FILE; git push -q -f https://github.com/cybermonklabs/legion $C:refs/heads/$2-control; echo "push $?"
