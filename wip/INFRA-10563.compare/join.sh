set -uo pipefail
# join.sh <branch> <name=commit>...: merge each commit onto a branch with no work tree; stop at a conflict and print its files
cd "$TMPDIR/impl/compare"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
branch=$1; shift
for one in "$@"; do
  name=${one%%=*}; c=$(git rev-parse "${one#*=}^{commit}")
  if git merge-base --is-ancestor "$c" "$branch"; then echo "$name is in"; continue; fi
  if ! T=$(git merge-tree --write-tree --name-only "$branch" "$c"); then echo "CONFLICT $name $c"; echo "$T" | head -30; exit 1; fi
  n=$(printf 'Join %s\n\nOmp-Session: 01a2d45a-0a32-7215-bdf4-25dbba53660d\nLegion-Role: implementer\n' "$name" | git commit-tree "$T" -p "$branch" -p "$c")
  git update-ref "refs/heads/$branch" "$n"; echo "$name $c -> $n"
done
