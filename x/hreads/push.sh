#!/bin/bash
# push.sh <full sha> <branch under INFRA-10462/>: pushes a commit that exists, and never an empty source, which would delete the branch
[[ $1 =~ ^[0-9a-f]{40}$ ]] && git -C /legion/scratch/tmp/i10462/clone1 cat-file -e "$1^{commit}" || { echo "REFUSED: no commit '$1'"; exit 1; }
[[ $2 =~ ^INFRA-10462/[a-z0-9-]+$ ]] || { echo "REFUSED: branch '$2'"; exit 1; }
git -C /legion/scratch/tmp/i10462/clone1 push --no-verify --force origin "$1:refs/heads/$2" > /tmp/hreads/push.$$ 2>&1; r=$?
tail -1 /tmp/hreads/push.$$; exit $r
