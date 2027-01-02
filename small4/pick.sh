#!/usr/bin/env bash
# pick.sh <newref> <commit ref> <onto ref>: the commit's change on another base, with its message
set -euo pipefail; cd /legion/scratch/tmp/impl; G="git -C w-lossj"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
t=$($G merge-tree --write-tree --merge-base="$2^" "$3" "$2") || { echo "conflict:"; echo "$t"; exit 1; }
c=$($G show -s --format=%B "$2" | $G commit-tree "$(sed -n 1p <<<"$t")" -p "$3"); $G update-ref "refs/keep/$1" "$c"; echo "$1 $c"; $G diff --stat "$3" "$c" | tail -25
