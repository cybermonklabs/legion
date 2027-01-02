#!/bin/bash
# ship.sh: push the tested merge to the pull request's branch and mark it ready
set -e
cd /legion/scratch/tmp/rq; G=/legion/repos/github.com/cybermonklabs/legion; C=$(cat mergehead); R=legion/INFRA-10507.ref-queues
git -C $G fetch -q --no-tags origin +refs/heads/main:refs/rq/main
git -C $G merge-tree --write-tree --name-only $C refs/rq/main > mt2.txt 2>&1 || { echo "main conflicts again:"; sed -n 2,6p mt2.txt; exit 7; }
git -C $G push -q origin $C:refs/heads/$R 2>&1 | grep -v '^remote' | tail -3
[ "$(git -C $G ls-remote origin refs/heads/$R | cut -f1)" = "$C" ] || { echo "origin does not hold $C"; exit 6; }
echo $C > head; echo $C > newhead; git -C $G rev-parse $(cat mergehead16)^2 > main; echo "pushed $C"
gh pr ready 21499 -R cybermonklabs/legion 2>&1 | tail -1
W=/legion/workspaces/cybermonklabs/legion/infra-10507.ref-queues
jj -R $W git fetch --remote origin --branch "exact:$R" 2>&1 | tail -1
jj -R $W new "exactly(remote_bookmarks(exact:\"$R\", exact:\"origin\"), 1)" 2>&1 | tail -1
jj -R $W log -r '@ | @-' --no-graph -T 'commit_id ++ " empty=" ++ empty ++ "\n"' | cut -c1-80
