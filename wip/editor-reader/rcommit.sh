#!/usr/bin/env bash
# rcommit.sh <base tree-ish> <message-file> <parent[,parent]> <path[=blob]>... : commits files of the light tree on a tree, prints the sha
set -euo pipefail
W=/legion/workspaces/cybermonklabs/legion/infra-10563.editor-reader T=$TMPDIR/er/rt
base=$1 msg=$(realpath "$2") parents=${3//,/ }; shift 3
export GIT_INDEX_FILE=$(mktemp -u); trap 'rm -f "$GIT_INDEX_FILE"' EXIT
git -C $W read-tree "$base"
for a in "$@"; do
  p=${a%%=*}
  if [ "$p" != "$a" ]; then b=$(git -C $W rev-parse "${a#*=}"); elif [ -f "$T/$p" ]; then b=$(git -C $W hash-object -w "$T/$p"); else git -C $W update-index --force-remove "$p"; continue; fi
  printf '100644 %s\t%s\n' "$b" "$p" | git -C $W update-index --add --index-info
done
export GIT_AUTHOR_NAME="legion-implementer[bot]" GIT_AUTHOR_EMAIL="343353655+legion-implementer[bot]@users.noreply.github.com"
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
git -C $W commit-tree "$(git -C $W write-tree)" $(printf -- '-p %s ' $parents) -F "$msg"
