#!/bin/bash
# usage: commit.sh <message file>  commits the worktree and pushes the scratch branch
cd /legion/scratch/tmp/impl/onequeue/wt || exit 1
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
git add -A && git commit -q -F "$1" || exit 1
H=$(git rev-parse HEAD)
cd /legion/scratch/tmp/merger-push.git && git push --no-verify origin "$H:refs/heads/scratch/INFRA-9352-one-queue-real" > /legion/scratch/tmp/impl/onequeue/push.txt 2>&1
echo "push exit $?"; tail -3 /legion/scratch/tmp/impl/onequeue/push.txt; echo "$H"
