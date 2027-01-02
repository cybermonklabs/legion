# revert.sh <landed commit of #22929> <tip of main> <commit that moved the floor | none> [--plain | --ran <version>,<version>…]: writes the revert to rv/revert.
# It takes back what #22929 changed, without the lines of the floor's commit: it compares with "main before #22929, with the floor moved".
# --ran names the versions of ours that production's schema_migrations holds: those files stay as they landed, the others are emptied.
set -eu
cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone
SQ=$(git rev-parse --verify "$1^{commit}"); M=$(git rev-parse --verify "$2^{commit}"); X=$(git rev-parse --verify "$SQ^")
git merge-base --is-ancestor $SQ $M || { echo "$1 is not in $2"; exit 1; }
if [ "$3" != none ]; then
  F=$(git rev-parse --verify "$3^{commit}"); t=$(git merge-tree --write-tree --merge-base=$F^ $X $F) || { echo "the floor does not fit on main before #22929"; echo "$t" | grep CONFLICT; exit 1; }
  X=$(git commit-tree $t -p $X -m "main before the deletion, with the floor moved")
fi
T=$(git merge-tree --write-tree --merge-base=$SQ $M $X) || { echo "$T" | grep CONFLICT; exit 1; }
D=packages/envoy/internal/dispatch/store/migrations; RAN=; [ "${4:-}" != --ran ] || RAN=$5
keeps() { case $1 in
  *_agreements_old_places_cut.up.sql) echo "no view answer_agreements, and no trigger between agreements and decision_keeps:|select to_regclass('public.answer_agreements');";;
  *_drop_decision_keeps.up.sql) echo "no table decision_keeps:|select to_regclass('public.decision_keeps');";;
  *_graph_tuples_old_agreements.up.sql) echo "no links kept_by and no values kept_text_sum:|select exists (select from public.graph_tuples where kind in ('kept_by', 'kept_text_sum'));";;
  *) echo "unknown file $1" >&2; exit 1;; esac; }
if [ "${4:-}" != --plain ]; then
  export GIT_INDEX_FILE=$TMPDIR/og/rv/index; rm -f $GIT_INDEX_FILE; git read-tree $T; seen=
  for f in $(git diff --name-only --diff-filter=A $SQ^ $SQ -- $D | grep '\.up\.sql$'); do
    n=$(basename $f); v=${n%%_*}
    case ",$RAN," in *",$v,"*) git update-index --add --cacheinfo 100644,$(git rev-parse $SQ:$f),$f; seen=$seen$v,; continue;; esac
    k=$(keeps $n)
    b=$(printf -- "-- replaces: %s sha256:%s\n-- Emptied before it ran in production. A database that ran the first text has %s\n--   %s\n-- The second try of this deletion follows under INFRA-10514, in new files.\nselect 1;\n" $n "$(git show $SQ:$f | sha256sum | cut -c1-64)" "${k%%|*}" "${k#*|}" | git hash-object -w --stdin)
    git update-index --add --cacheinfo 100644,$b,$f
  done
  [ "$seen" = "${RAN:+$RAN,}" ] || { echo "--ran $RAN names a version that is not one of ours, or not in their order: $seen"; exit 1; }
  T=$(git write-tree)
fi
V=$(git ls-tree -r --name-only $SQ -- $D | grep -o -E '[0-9]{14}_(agreements_old_places_cut|drop_decision_keeps|graph_tuples_old_agreements)' | cut -c1-14 | paste -sd, | sed 's/,/, /g')
if [ -n "$RAN" ]; then W="Production has run $(echo $RAN | sed 's/,/, /g'): that text stays as it landed, and the others are empty."; else W="Production has run none of them: all three are empty."; fi
R=$(sed -e "s/@VERSIONS@/$V/" -e "s/@RAN@/$W/" $TMPDIR/og/revert-msg.txt | git commit-tree $T -p $M -F -); echo $R > $TMPDIR/og/rv/revert${4:+${4}}; echo $R > $TMPDIR/og/rv/revert
echo "revert ${R:0:12}:$(git diff --shortstat $M $R)"
