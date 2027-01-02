set -e
cd "$LEGION_WORKSPACE"; export GIT_INDEX_FILE="$TMPDIR/measure.index"; rm -f "$GIT_INDEX_FILE"
git fetch -q origin INFRA-10574/measure; H=$(git rev-parse FETCH_HEAD); git read-tree $H
add() { b=$(git hash-object -w "$1"); git update-index --add --cacheinfo 100644,$b,scratch/infra-10574/$2; }
for f in joined-suite real2 control-old2 two-reds rows-check rows-full rows-inbox shell-row save-scratch; do add "$TMPDIR/$f.sh" $f.sh; done
add /legion/scratch/infra-10574-rows/same-rows-scratch.e2e.ts same-rows-scratch.e2e.ts; add /legion/scratch/infra-10574-rows/rows.sh rows.sh
for f in /legion/scratch/infra-10574-measure/pr/*.md; do add "$f" $(basename "$f"); done; add "$TMPDIR/ut.sh" scripts/ut.sh
add "$TMPDIR/runs.md" runs.md; add "$TMPDIR/ci-red.md" ci-red.md; add "$TMPDIR/observed.txt" observed.txt; add "$TMPDIR/control.txt" control.txt; add "$TMPDIR/rec.tar.xz" rec.tar.xz; add "$TMPDIR/rows-inbox-control.sh" rows-inbox-control.sh; add "$TMPDIR/main-join.txt" main-join.txt; for f in /legion/scratch/infra-10574-measure/*.py; do add "$f" measure-$(basename "$f"); done
for f in /legion/scratch/infra-10574-measure/scripts/*; do add "$f" scripts/$(basename "$f"); done
T=$(git write-tree); [ "$T" = "$(git rev-parse $H^{tree})" ] && { echo "nothing new"; exit 0; }
C=$(git commit-tree $T -p $H -m "scratch: the newest scripts and the draft of the body (INFRA-10574)"); git push -q origin $C:refs/heads/INFRA-10574/measure; echo "saved $C"
