set -euo pipefail
# third-commit.sh <revision that holds #22326>: the third pull request as one tree on it, without wip/
cd "$TMPDIR/impl/compare"
on=$1
T=$(git merge-tree --write-tree --name-only --merge-base="${3:-aeec8ce39c1424aae43b827814ceb5367ff24307}" "$on" "${2:-pr3}") || { echo "CONFLICT"; echo "$T" | head -20; exit 1; }
index="$TMPDIR/impl/third.index"; rm -f "$index"; export GIT_INDEX_FILE=$index
git read-tree "$T"; git rm -rqf --cached --sparse -- wip; git write-tree
rm -f "$index"
