#!/bin/bash
# plant1.sh <commit file> <out file> <path> <file>: a scratch commit with one file replaced, pushed to scratch/INFRA-9025-planted
set -euo pipefail; cd /legion/scratch/tmp; G="git -C /legion/scratch/tmp/no"; P=$(cat "$1")
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
export GIT_INDEX_FILE=$(mktemp -u); $G read-tree "$P"; b=$($G hash-object -w "$4"); $G update-index --cacheinfo "${5:-100644},$b,$3"; N=$($G write-tree); rm -f "$GIT_INDEX_FILE"
K=$($G commit-tree "$N" -p "$P" -m "Scratch: log what a test saw"); [ ${#K} = 40 ]; $G push -q -f origin "+$K:refs/heads/scratch/INFRA-9025-planted${6:-}"; echo "$K" > "$2"; echo "$K"
