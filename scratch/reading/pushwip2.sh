#!/bin/bash
# pushwip2.sh: commit the own files above joined.head with the pushed wip head as the only parent, and push them from a small repository; only while joined.head has not moved since that head
set -uo pipefail
cd /legion/scratch/tmp/r8402; G=/legion/repos/github.com/cybermonklabs/legion/.git; J=$(cat joined.head); O=$(cat wip.head)
git --git-dir=$G merge-base --is-ancestor $J $O || { echo "joined.head moved: use pushwip.sh" >&2; exit 1; }
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
W=$(./mkwip.sh $J m2.txt | tail -1)
N=$(git --git-dir=$G commit-tree "$W^{tree}" -p $O -F "$PWD/m2.txt")
[[ $N =~ ^[0-9a-f]{40}$ ]] || { echo "no commit: [$W] [$N]" >&2; exit 1; }
git --git-dir=$G diff --stat $O $N | tail -12 >&2
bash /legion/scratch/tmp/rs/mini.sh $N $O infra-8402/reading-wip $O | tail -3 > wip.push; cat wip.push >&2
grep -q "^$N" wip.push || exit 1
echo $N > wip.head; echo $N
