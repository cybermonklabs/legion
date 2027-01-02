cd "$LEGION_WORKSPACE"; export D=$TMPDIR/impl10507; H=$(cat $D/c5); M=$1; P=packages/envoy/internal/dispatch; LF=$P/store/testdata/lock_form_migrations.txt; export GIT_INDEX_FILE=$D/idx6; rm -f $D/idx6
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"; TR=$'Omp-Session: 01a2cf7d-b0e2-7c08-9743-9c125473a141\nLegion-Role: implementer'
R=refs/heads/legion/INFRA-10507.step-values
for i in 1 2 3 4 5; do git cat-file -e $M 2>/dev/null && break; timeout 150 git fetch -q origin $M || echo "fetch $i failed"; done; git cat-file -e $M || exit 1; echo $M > $D/main6
git merge-tree --write-tree --name-only $M $H > $D/mt6; echo "merge exit $?"; grep CONFLICT $D/mt6 | cut -c1-160
[ "$(grep CONFLICT $D/mt6 | grep -vc "$LF")" = 0 ] || { echo "another conflict than the known list"; exit 1; }
git read-tree $(head -1 $D/mt6)
if grep -q CONFLICT $D/mt6; then
  git show $M:$LF > $D/lf.main; LC_ALL=C sort -c $D/lf.main && echo "main's list is sorted"
  git diff $(git merge-base $M $H) $H -- $LF | grep '^[-+]2' > $D/lf.ours; cat $D/lf.ours
  grep -q '^-' $D/lf.ours && { echo "we also take lines out"; exit 1; }
  sed 's/^+//' $D/lf.ours > $D/lf.add; awk -v add=$D/lf.add 'BEGIN{while((getline l < add)>0) o[++n]=l; i=1} /^2/{while(i<=n && o[i]<$0) print o[i++]} {print} END{while(i<=n) print o[i++]}' $D/lf.main > $D/lf.new; diff $D/lf.main $D/lf.new
  git update-index --add --cacheinfo 100644,$(git hash-object -w $D/lf.new),$LF
fi
C=$(git commit-tree $(git write-tree) -p $H -p $M -m "Merge main into legion/INFRA-10507.step-values (INFRA-10507)" -m "Both sides add names to the list of migrations in the lock form. The list keeps all of them in order." -m "$TR"); echo $C > $D/c7; echo "commit $C"
echo "our five migrations changed: $(git diff --name-only $H $C -- $P/store/migrations | grep -c 2027010105200)"; echo "files against main: $(git diff --name-only $M $C | wc -l)"
for f in bazel/test-case-exceptions.tsv packages/envoy/cmd/dispatch/startup_store_loops.go $P/api/tests/inbox/inbox_approval_gate_test.go $P/asof/shadows_test.go $LF; do a=$(git diff $(cat $D/main4) $H -- $f | grep '^[-+]' | grep -v '^+++\|^---' | md5sum); b=$(git diff $M $C -- $f | grep '^[-+]' | grep -v '^+++\|^---' | md5sum); [ "$a" = "$b" ] && echo "same change as before: $f" || { echo "DIFFERS: $f"; BAD=1; }; done
echo "== removed names still used"; git grep -nE '\bGATED_STEPS\b|gatedStepsWithout' $C -- packages plugins scripts | cut -c42-200 | grep -v packages/daemon/ | head | tee $D/removed; [ -s $D/removed ] && BAD=1
echo "== conflict marks"; git grep -lE '^(<<<<<<<|>>>>>>>) ' $C -- $P/store/testdata packages/envoy/cmd/dispatch bazel | head -3
[ "$2" = push ] || exit 0
[ -z "$BAD" ] || { echo "not pushed: read the lines above"; exit 1; }
[ "$(git ls-remote origin $R | cut -f1)" = $H ] || { echo "origin moved"; exit 1; }
git push origin $C:$R 2>&1 | tail -2; echo "origin: $(git ls-remote origin $R | cut -f1)"; date -u +%H:%M:%SZ
