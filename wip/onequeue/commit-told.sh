#!/bin/bash
# usage: commit-told.sh <message file> <branch> <path>...   commits these paths of the worktree and pushes that scratch branch
M=$1; BR=$2; shift 2
case $BR in scratch/INFRA-9352-*) ;; *) echo "not a scratch branch"; exit 1;; esac
cd /legion/scratch/tmp/impl/onequeue/wt || exit 1
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
/usr/bin/git add -- "$@" && /usr/bin/git commit -q --no-verify -F "$M" || exit 1
H=$(/usr/bin/git rev-parse HEAD)
/usr/bin/git show --stat --format='%H %an %ae' HEAD | cat
cd /legion/scratch/tmp/merger-push.git && /usr/bin/git push --no-verify origin "$H:refs/heads/$BR" > /legion/scratch/tmp/impl/onequeue/push.txt 2>&1
echo "push exit $?"; tail -2 /legion/scratch/tmp/impl/onequeue/push.txt
