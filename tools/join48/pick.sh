#!/usr/bin/env bash
# pick.sh <onto> <commit>...: carries the commits onto <onto>; prints the last one.
cd /legion/scratch/tmp/edit-size.EMSQLO || exit 1; unset GIT_INDEX_FILE GIT_NO_LAZY_FETCH; G="git -C push-clone.git"; cur=$1; shift
for c; do
 $G merge-tree --write-tree --name-only --merge-base="$c^" "$cur" "$c" > join48/pick.txt || { echo "STOP at $c" >&2; cat join48/pick.txt >&2; exit 1; }
 cur=$($G log -1 --format=%B "$c" | GIT_AUTHOR_NAME="$($G log -1 --format=%an "$c")" GIT_AUTHOR_EMAIL="$($G log -1 --format=%ae "$c")" GIT_AUTHOR_DATE="$($G log -1 --format=%aI "$c")" GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' $G commit-tree "$(head -1 join48/pick.txt)" -p "$cur" -F -)
done; echo "$cur"
