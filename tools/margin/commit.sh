#!/usr/bin/env bash
# commit.sh <parent> <message file> <path> <file> [<path> <file>…]: prints the new commit.
set -euo pipefail
cd /legion/scratch/tmp/edit-size.EMSQLO; unset GIT_INDEX_FILE GIT_NO_LAZY_FETCH
p=$1 m=$2; shift 2
export GIT_INDEX_FILE; GIT_INDEX_FILE=$(mktemp -u)
git -C push-clone.git read-tree "$p"
while (($#)); do b=$(git -C push-clone.git hash-object -w "$PWD/$2"); git -C push-clone.git update-index --add --cacheinfo "100644,$b,$1"; shift 2; done
t=$(git -C push-clone.git write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
git -C push-clone.git commit-tree "$t" -p "$p" -F "$PWD/$m"
