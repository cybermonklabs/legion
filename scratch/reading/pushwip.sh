#!/bin/bash
# pushwip.sh: commit the own files above joined.head, with the pushed wip head as second parent, and push
set -euo pipefail
cd /legion/scratch/tmp/r8402; G=/legion/repos/github.com/cybermonklabs/legion/.git; J=$(cat joined.head)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
W=$(./mkwip.sh $J m2.txt | tail -1); O=$(git -C $G ls-remote origin refs/heads/infra-8402/reading-wip | cut -f1)
git -C $G cat-file -e "$O^{commit}"
N=$(git -C $G commit-tree "$W^{tree}" -p $J -p $O -F "$PWD/m2.txt")
[[ $N =~ ^[0-9a-f]{40}$ && $O =~ ^[0-9a-f]{40}$ ]] || { echo "no commit to push: [$N] [$O]" >&2; exit 1; }
git -C $G push origin $N:refs/heads/infra-8402/reading-wip >&2
echo $N > wip.head; echo $N
