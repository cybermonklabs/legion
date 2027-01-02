#!/usr/bin/env bash
# commit.sh <parent> <message-file> : commits the named paths of the working copy on <parent>, prints the sha
set -euo pipefail
W=/legion/workspaces/cybermonklabs/legion/infra-10563.editor-reader
parent=$1 msg=$2
export GIT_INDEX_FILE=$(mktemp -u)
trap 'rm -f "$GIT_INDEX_FILE"' EXIT
git -C $W read-tree "$parent"
while read -r p; do
  if [ -f "$W/$p" ]; then
    printf '100644 %s\t%s\n' "$(git -C $W hash-object -w "$W/$p")" "$p" | git -C $W update-index --add --index-info
  else git -C $W update-index --force-remove "$p"; fi
done < $TMPDIR/er/work/paths.txt
tree=$(git -C $W write-tree)
export GIT_AUTHOR_NAME="legion-implementer[bot]" GIT_AUTHOR_EMAIL="343353655+legion-implementer[bot]@users.noreply.github.com"
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
git -C $W commit-tree "$tree" -p "$parent" -F "$msg"
