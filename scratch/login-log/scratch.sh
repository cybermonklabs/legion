#!/usr/bin/env bash
# scratch.sh N DIR MSG: commit the part's files of DIR on the base as login-log-N and push the scratch branch
cd /legion/scratch/tmp/impl || exit 2
B=4f8b68bc9179447884b6e0498ad017fc4e00fd62
echo "start $(date -u +%T)"
bash commit1.sh login-log-$1 $B $2 $3 $(cat login-log/files.txt) || exit 1
c=$(git -C w-lossj rev-parse refs/keep/login-log-$1)
git -C w-lossj -c pack.threads=1 push -q origin $c:refs/heads/legion/INFRA-9351.wip-log-$1 && echo "pushed $1 $c $(date -u +%T)"
