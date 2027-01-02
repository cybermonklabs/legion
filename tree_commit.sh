# tree_commit.sh <base commit> <message file> <dir> [empty file ...]: a commit on the base with each file of <dir>, and the
# named empty files, at its path under packages/envoy/internal/dispatch; made from trees alone. Prints the new SHA first.
cd /legion/scratch/tmp/clones/pr1-merge || exit 1
B=$1 M=$2 W=$(realpath "$3"); shift 3; D=${TREE:-packages/envoy/internal/dispatch}
I=$(mktemp -d /legion/scratch/tmp/keyed/index.XXXXXX); export GIT_INDEX_FILE=$I/index
git read-tree "$B" || exit 1
(cd "$W" && find . -type f -printf '%P\n') | sort > $I/files
while read -r f; do git update-index --add --cacheinfo "100644,$(git hash-object -w "$W/$f"),$D/$f" || exit 1; done < $I/files
E=$(git hash-object -w --stdin < /dev/null)
for f in "$@"; do git update-index --add --cacheinfo "100644,$E,$D/$f" || exit 1; done
T=$(git write-tree --missing-ok) || exit 1
unset GIT_INDEX_FILE
N='legion-implementer[bot]' A='343353655+legion-implementer[bot]@users.noreply.github.com'
C=$(GIT_AUTHOR_NAME="$N" GIT_AUTHOR_EMAIL="$A" GIT_COMMITTER_NAME="$N" GIT_COMMITTER_EMAIL="$A" git commit-tree "$T" -p "$B" -F "$M") || exit 1
echo "$C"; rm "$I/files" "$I/index"; rmdir "$I"
git diff-tree -r --name-status "$B" "$C"
