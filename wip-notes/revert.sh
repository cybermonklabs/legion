# revert.sh <landed commit of #22929> <tip of main> <commit that moved the floor | none> [--no-entries]: writes the revert to rv/revert.
# It takes back what #22929 changed, without the lines of the floor's commit: it compares with "main before #22929, with the floor moved".
set -eu
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone
SQ=$(git rev-parse --verify "$1^{commit}"); M=$(git rev-parse --verify "$2^{commit}"); X=$(git rev-parse --verify "$SQ^")
git merge-base --is-ancestor $SQ $M || { echo "$1 is not in $2"; exit 1; }
if [ "$3" != none ]; then
  F=$(git rev-parse --verify "$3^{commit}"); t=$(git merge-tree --write-tree --merge-base=$F^ $X $F) || { echo "the floor does not fit on main before #22929"; echo "$t" | grep CONFLICT; exit 1; }
  X=$(git commit-tree $t -p $X -m "main before the deletion, with the floor moved")
fi
T=$(git merge-tree --write-tree --merge-base=$SQ $M $X) || { echo "$T" | grep CONFLICT; exit 1; }
E=packages/envoy/internal/pgmigrate/cmd/edited-migrations/main.go
if [ "${4:-}" != --no-entries ]; then
  git show $T:$E > $TMPDIR/og/rv/main.go; python3 -I $TMPDIR/og/withdrawn.py $TMPDIR/og/rv/main.go $TMPDIR/og/rv/identities; gofmt -l $TMPDIR/og/rv/main.go
  export GIT_INDEX_FILE=$TMPDIR/og/rv/index; rm -f $GIT_INDEX_FILE; git read-tree $T
  git update-index --cacheinfo 100644,$(git hash-object -w $TMPDIR/og/rv/main.go),$E; T=$(git write-tree)
fi
R=$(git commit-tree $T -p $M -F $TMPDIR/og/revert-msg.txt); echo $R > $TMPDIR/og/rv/revert${4:-}
echo "revert ${R:0:12}:$(git diff --shortstat $M $R)"
