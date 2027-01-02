set -euo pipefail
# commit-lite.sh <branch> <base tree> <message> <extra parent or ''>: commit the files of lite/ that differ from a tree onto a branch
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
cd "$TMPDIR/impl/compare"; branch=$1 base=$2 message=$3 more=${4:-}; lite=${LITE:-$TMPDIR/impl/lite}
index="$TMPDIR/impl/lite.index"; rm -f "$index"; export GIT_INDEX_FILE=$index; git read-tree "$base"
while IFS= read -r f; do
  blob=$(git hash-object -w "$lite/$f"); was=$(git ls-files -s -- "$f" | cut -d' ' -f1,2)
  mode=100644; [ -x "$lite/$f" ] && mode=100755
  [ "$was" = "$mode $blob" ] || git update-index --add --cacheinfo "$mode,$blob,$f"
done < <(cd "$lite" && find . -type f -not -path '*/node_modules/*' | sed 's#^\./##')
tree=$(git write-tree); unset GIT_INDEX_FILE; rm -f "$index"
p=(-p "$branch"); [ -z "$more" ] || p+=(-p "$more")
c=$(printf '%s\n\nOmp-Session: 01a2d45a-0a32-7215-bdf4-25dbba53660d\nLegion-Role: implementer\n' "$message" | git commit-tree "$tree" "${p[@]}")
git update-ref "refs/heads/$branch" "$c"; git diff-tree --stat -r "$base" "$c" | tail -25; echo "$c"
