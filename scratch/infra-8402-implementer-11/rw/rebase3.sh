# usage: rebase3.sh <new tip>   carries the three commits onto it by three-way merges of trees; prints the new commits
set -uo pipefail
export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git
export GIT_AUTHOR_NAME="legion-implementer[bot]" GIT_AUTHOR_EMAIL="343353655+legion-implementer[bot]@users.noreply.github.com" GIT_COMMITTER_NAME="legion-implementer[bot]" GIT_COMMITTER_EMAIL="343353655+legion-implementer[bot]@users.noreply.github.com"
N=$1; B=$(cat $TMPDIR/rw/base.sha); new=$N; old=$B; : > $TMPDIR/rw/rebased
for c in $(cat $TMPDIR/rw/asks3.sha) $(cat $TMPDIR/rw/quotes3.sha) $(cat $TMPDIR/rw/checks.sha); do
  out=$(git merge-tree --write-tree --merge-base=$old $new $c); r=$?; t=$(head -1 <<<"$out")
  if [ $r != 0 ]; then
    F=$(sed 1d <<<"$out" | sed '/^$/,$d' | cut -f2 | sort -u); k=$(git commit-tree $t -p $new -m conflict); S=$(mktemp -d)
    echo "settling for $c: $F"; for f in $F; do case $f in */testdata/calls/*.json|*/doctext/BUILD.bazel) ;; *) echo "UNKNOWN CONFLICT $f"; exit 1;; esac; done
    python3 -I $TMPDIR/rw/resolve.py $S $k $old $new $c $F; t=$(bash $TMPDIR/rw/treewith.sh $S $k $F); rm -rf $S
  fi
  n=$(git log -1 --format=%B $c | git commit-tree $t -p $new -F -)
  echo "$c -> $n"; echo $n >> $TMPDIR/rw/rebased; old=$c; new=$n
done
