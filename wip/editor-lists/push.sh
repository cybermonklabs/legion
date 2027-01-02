#!/usr/bin/env bash
# gitpush.sh <message file> <path>...: commits the paths of the page-writer copy on the branch's head, without jj's slow snapshot, and pushes.
set -euo pipefail
G=/legion/repos/github.com/cybermonklabs/legion W=/legion/workspaces/cybermonklabs/legion/infra-10563.editor-lists B=${B:-legion/INFRA-10563.editor-lists}
msg=$1; shift
git -C $G fetch -q origin "+refs/heads/$B:refs/remotes/origin/$B"
parent=${PARENT:-$(git -C $G rev-parse "refs/remotes/origin/$B")}
export GIT_INDEX_FILE=$TMPDIR/el/index.$$
git -C $G read-tree "$parent"
for p in "$@"; do
  if [[ -e $W/$p ]]; then git -C $G update-index --add --cacheinfo "100644,$(git -C $G hash-object -w "$W/$p"),$p"; else git -C $G update-index --force-remove "$p"; fi
done
tree=$(git -C $G write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
commit=$(git -C $G commit-tree "$tree" -p "$parent" -F "$msg")
git -C $G diff --stat "$parent" "$commit"
git -C $G push origin "$commit:refs/heads/$B"
echo "$commit"
