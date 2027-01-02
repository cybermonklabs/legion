#!/usr/bin/env bash
# join.sh <newref> <ref> <ref> <subject>: a merge of two refs without a conflict
set -euo pipefail; cd /legion/scratch/tmp/impl; G="git -C w-lossj"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
t=$($G merge-tree --write-tree "$2" "$3"); [ "$(wc -w <<<"$t")" = 1 ] || { echo "$t"; exit 1; }
c=$(printf '%s\n\nLegion-Role: implementer\nOmp-Session: 01a2b865-3517-7e94-9c3c-86325a5224dd\n' "$4" | $G commit-tree "$t" -p "$2" -p "$3"); $G update-ref "refs/keep/$1" "$c"; echo "$1 $c"
