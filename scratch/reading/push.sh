#!/bin/bash
# push.sh <commit> <branch>: push with a small pack; prints the commit only once origin holds it
set -eu
G=/legion/repos/github.com/cybermonklabs/legion/.git
C=$1; B=$2
[[ $C =~ ^[0-9a-f]{40}$ ]] || { echo "not a commit: $C" >&2; exit 2; }
git -C "$G" cat-file -e "$C^{commit}"
for n in 1 2 3 4 5; do [ $n = 1 ] || sleep 20
  if git -C "$G" -c pack.threads=1 -c pack.window=0 -c pack.windowMemory=8m -c core.deltaBaseCacheLimit=8m -c core.packedGitLimit=64m -c core.packedGitWindowSize=1m push -q --no-thin origin "$C:refs/heads/$B"; then
    [ "$(git -C "$G" ls-remote origin "refs/heads/$B" | cut -f1)" = "$C" ] && { echo "$C"; exit 0; }
  fi
done
exit 1
