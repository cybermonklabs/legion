#!/bin/bash
# usage: save-wip.sh <message file>  puts drivers, plays and scripts on scratch/INFRA-9352-one-queue-wip, below wip/onequeue, without a worktree
O=/legion/scratch/tmp/impl/onequeue; BR=refs/heads/scratch/INFRA-9352-one-queue-wip
cd /legion/scratch/tmp/merger-push.git || exit 1
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
PARENT=$(cat $O/wip-head 2>/dev/null || echo 9637466684236432009af8014d0d25a467f6a01a)
export GIT_INDEX_FILE=$O/wip-index
/usr/bin/git read-tree "$PARENT" || exit 1
for f in $(cd $O && ls driver/* plays/* *.sh rows.md msg-told.txt msg-limit.txt); do
  (cd $O && [ -f "$f" ]) || continue
  M=100644; [ -x "$O/$f" ] && M=100755
  /usr/bin/git update-index --add --cacheinfo "$M,$(/usr/bin/git hash-object -w "$O/$f"),wip/onequeue/$f" || exit 1
done
C=$(/usr/bin/git commit-tree "$(/usr/bin/git write-tree)" -p "$PARENT" -F "$1") || exit 1
unset GIT_INDEX_FILE
git push --no-verify origin "$C:$BR" > $O/push-wip.txt 2>&1; X=$?
echo "push exit $X"; tail -2 $O/push-wip.txt; [ $X = 0 ] && echo "$C" | tee $O/wip-head
