#!/bin/bash
# commit.sh <parent> <dir laid out like the repository, with its own git> <from ref of dir> <to ref of dir> <message file> : prints the new commit
set -u
parent=$1; dir=$2; from=$3; to=$4; msg=$5
cd /legion/scratch/tmp/i10462/clone1 || exit 1
export GIT_INDEX_FILE=/tmp/hdeploys-index.$$
git read-tree "$parent" || exit 1
git -C "$dir" diff --binary --no-renames --full-index "$from" "$to" > "$GIT_INDEX_FILE.patch"
git apply --cached "$GIT_INDEX_FILE.patch" || exit 1
tree=$(git write-tree) || exit 1
git commit-tree "$tree" -p "$parent" -F "$msg"
rm -f "$GIT_INDEX_FILE" "$GIT_INDEX_FILE.patch"
