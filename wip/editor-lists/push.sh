#!/usr/bin/env bash
# push.sh <branch> <message file> <path>...: commits the paths of the quick tree on the branch's head and pushes, without jj's slow snapshot
set -euo pipefail
G=/legion/repos/github.com/cybermonklabs/legion W=${W:-$TMPDIR/el/tree} B=$1 msg=$2; shift 2
git -C $G fetch -q origin "+refs/heads/$B:refs/remotes/origin/$B"
parent=${PARENT:-$(git -C $G rev-parse "refs/remotes/origin/$B")}
export GIT_INDEX_FILE=$TMPDIR/el/index.$$
git -C $G read-tree "$parent"
for p in "$@"; do
  if [[ -e $W/$p ]]; then mode=100644; [[ -x $W/$p ]] && mode=100755; git -C $G update-index --add --cacheinfo "$mode,$(git -C $G hash-object -w "$W/$p"),$p"; else git -C $G update-index --force-remove "$p"; fi
done
tree=$(git -C $G write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
commit=$(git -C $G commit-tree "$tree" -p "$parent" -F <(cat "$msg"; printf "\nOmp-Session: 01a2d53b-314f-70bf-9bf0-96d5f92a459f\nLegion-Role: implementer\n"))
git -C $G --no-pager diff --stat "$parent" "$commit"
git -C $G push -q origin "$commit:refs/heads/$B"
echo "$commit"
