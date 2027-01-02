set -euo pipefail
# commit-files.sh <branch> <message> <file>...: commit work tree files onto a branch, with no refresh of the whole index
cd "$TMPDIR/impl/compare"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
branch=$1 message=$2; shift 2
index="$TMPDIR/impl/commit.index"; rm -f "$index"
GIT_INDEX_FILE=$index git read-tree "$branch"
for f in "$@"; do
  if [ -e "$f" ]; then
    mode=100644; [ -x "$f" ] && mode=100755
    GIT_INDEX_FILE=$index git update-index --add --cacheinfo "$mode,$(git hash-object -w "$f"),$f"
  else GIT_INDEX_FILE=$index git update-index --force-remove "$f"; fi
done
tree=$(GIT_INDEX_FILE=$index git write-tree); rm -f "$index"
c=$(printf '%s\n\nOmp-Session: 01a2d45a-0a32-7215-bdf4-25dbba53660d\nLegion-Role: implementer\n' "$message" | git commit-tree "$tree" -p "$branch")
git update-ref "refs/heads/$branch" "$c"
if [ "$(git symbolic-ref --short HEAD)" = "$branch" ]; then git add -- "$@"; fi
git diff-tree --no-commit-id --stat -r "$c"; echo "$c"
