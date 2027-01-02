#!/usr/bin/env bash
# stack.sh <base commit>: two commits on it, small points then epoch; writes final1.commit final2.commit
set -euo pipefail; cd /legion/scratch/tmp; B=$1
export GIT_AUTHOR_NAME="$(git -C no log -1 --format=%an "$(cat epoch2.commit)")" GIT_AUTHOR_EMAIL="$(git -C no log -1 --format=%ae "$(cat epoch2.commit)")"
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
put() { local t; t=$(git -C no merge-tree --write-tree --no-messages --merge-base="$1" "$3" "$2") || { echo "CONFLICT $2"; echo "$t" | cut -f2 | sort -u; exit 1; }; git -C no log -1 --format=%B "$2" | git -C no commit-tree "$t" -p "$3"; }
put "$(cat next3.commit)" "$(cat after1.commit)" "$B" > final1.commit
put "$(cat epoch-base2.commit)" "$(cat epoch2.commit)" "$(cat final1.commit)" > final2.commit
git -C no diff --stat "$B" "$(cat final2.commit)" | tail -18
