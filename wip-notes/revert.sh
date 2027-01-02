# revert.sh <landed commit of #22929> <tip of main> <commit that moved the floor | none> [--plain]: writes the revert to rv/revert.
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
D=packages/envoy/internal/dispatch/store/migrations
if [ "${4:-}" != --plain ]; then
  export GIT_INDEX_FILE=$TMPDIR/og/rv/index; rm -f $GIT_INDEX_FILE; git read-tree $T
  for f in $(git diff --name-only --diff-filter=A $SQ^ $SQ -- $D | grep '\.up\.sql$'); do
    b=$(printf -- '-- replaces: %s sha256:%s\n-- Taken back before it ran in production. A database that ran the first text keeps what it did.\nselect 1;\n' "$(basename $f)" "$(git show $SQ:$f | sha256sum | cut -c1-64)" | git hash-object -w --stdin)
    git update-index --add --cacheinfo 100644,$b,$f
  done
  T=$(git write-tree)
fi
V=$(git ls-tree -r --name-only $SQ -- packages/envoy/internal/dispatch/store/migrations | grep -o -E '[0-9]{14}_(agreements_old_places_cut|drop_decision_keeps|graph_tuples_old_agreements)' | cut -c1-14 | paste -sd, | sed 's/,/, /g')
R=$(sed "s/@VERSIONS@/$V/" $TMPDIR/og/revert-msg.txt | git commit-tree $T -p $M -F -); echo $R > $TMPDIR/og/rv/revert${4:-}
echo "revert ${R:0:12}:$(git diff --shortstat $M $R)"
