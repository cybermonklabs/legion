cd "$LEGION_WORKSPACE"; export D=$TMPDIR/impl10507; H=$(cat $D/c5); M=$1; X=506403450afcf30b514ec014996fbba51ad81d42; P=packages/envoy/internal/dispatch; LF=$P/store/testdata/lock_form_migrations.txt; FX=packages/contracts/fixtures/dispatch-api/my-answers-head-v2.json; export GIT_INDEX_FILE=$D/idx8; rm -f $D/idx8
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"; TR=$'Omp-Session: 01a2cf7d-b0e2-7c08-9743-9c125473a141\nLegion-Role: implementer'
R=refs/heads/legion/INFRA-10507.step-values
for c in $M $X; do for i in 1 2 3 4 5; do git cat-file -e $c 2>/dev/null && break; timeout 200 git fetch -q --no-write-fetch-head origin $c || echo "fetch $c $i failed"; done; git cat-file -e $c || exit 1; done
git merge-tree --write-tree --name-only $M $H > $D/mt8; echo "merge exit $?"; grep CONFLICT $D/mt8 | cut -c1-160
[ "$(grep CONFLICT $D/mt8 | grep -vc "$LF")" = 0 ] || { echo "another conflict than the known list"; exit 1; }
git read-tree $(head -1 $D/mt8); NOTE=""
if grep -q CONFLICT $D/mt8; then
  git show $M:$LF > $D/lf.main; git diff $(git merge-base $M $H) $H -- $LF | grep '^[-+]2' > $D/lf.ours; grep -q '^-' $D/lf.ours && { echo "we also take lines out"; exit 1; }
  sed 's/^+//' $D/lf.ours > $D/lf.add; awk -v add=$D/lf.add 'BEGIN{while((getline l < add)>0) o[++n]=l; i=1} /^2/{while(i<=n && o[i]<$0) print o[i++]} {print} END{while(i<=n) print o[i++]}' $D/lf.main > $D/lf.new; diff $D/lf.main $D/lf.new
  git update-index --add --cacheinfo 100644,$(git hash-object -w $D/lf.new),$LF; NOTE="Both sides add names to the list of migrations in the lock form. The list keeps all of them in order. "
fi
echo "== fixture: main against the repair"; git diff $M $X -- $FX | grep '^[-+]' | cut -c1-120
if [ "$(git diff $M $X -- $FX | grep '^[-+]' | grep -vc '^+++\|^---')" = 3 ]; then git update-index --cacheinfo 100644,$(git rev-parse $X:$FX),$FX; NOTE="${NOTE}The three lines in my-answers-head-v2.json come from #22344, which repairs main: an answer there now carries its labels."; elif git diff --quiet $M $X -- $FX; then echo "main has the repair"; else echo "not the three lines"; exit 1; fi
C=$(git commit-tree $(git write-tree) -p $H -p $M -m "Merge main into legion/INFRA-10507.step-values (INFRA-10507)" -m "${NOTE:-No conflict.}" -m "$TR"); echo $C > $D/c8; echo $M > $D/main8; echo "commit $C"
echo "our five migrations changed: $(git diff --name-only $H $C -- $P/store/migrations | grep -c 2027010105200)"; echo "files against main: $(git diff --name-only $M $C | wc -l)"
for f in $(git diff --name-only $M $C); do [ $f = $FX ] && continue; a=$(git diff $(cat $D/main4) $H -- $f | grep '^[-+]' | grep -v '^+++\|^---' | md5sum); b=$(git diff $M $C -- $f | grep '^[-+]' | grep -v '^+++\|^---' | md5sum); [ "$a" = "$b" ] || { echo "DIFFERS: $f"; BAD=1; }; done
git grep -nE '\bGATED_STEPS\b|gatedStepsWithout' $C -- packages plugins scripts | cut -c42-200 | head | tee $D/removed; [ -s $D/removed ] && BAD=1
[ -z "$BAD" ] || { echo "not pushed: read the lines above"; exit 1; }
[ "$2" = push ] || exit 0
[ "$(git ls-remote origin $R | cut -f1)" = $H ] || { echo "origin moved"; exit 1; }
git push origin $C:$R 2>&1 | tail -2; echo "origin: $(git ls-remote origin $R | cut -f1)"; date -u +%H:%M:%SZ
