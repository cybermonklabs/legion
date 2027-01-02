cd /legion/workspaces/cybermonklabs/legion/infra-10514.old-gone
M=$(git ls-remote origin refs/heads/main | cut -f1); git fetch -q origin $M
C=$(jj log --ignore-working-copy -r @ --no-graph -T commit_id); S=packages/envoy/internal/dispatch/store/migrations/
echo "main ${M:0:12}, mine ${C:0:12}"
git merge-tree --write-tree --name-only $C $M | grep CONFLICT || echo "no conflict"
new=$(comm -13 <(git ls-tree -r --name-only $C $S | sort) <(git ls-tree -r --name-only $M $S | sort))
echo "new migrations on main: $(echo "$new" | grep -c .)"
for f in $new; do git show $M:$f | grep -q "artifacts_row_security_propagate\|decision_keeps\|answer_agreements\|kept_by\|kept_text_sum" && echo "LOOK: $f"; done
B=$(git merge-base $C $M); echo "other new uses on main:"; git diff -U0 $B $M -- . ":!$S" | awk '/^\+\+\+ /{f=substr($2,3)} /^\+[^+]/ && /decision_keeps|answer_agreements|[^a-z_]kept_by[^a-z_]|kept_text_sum/ {c[f]++} END {for (k in c) print "  " c[k], k}'
echo "newest on main: $(git ls-tree -r --name-only $M $S | sed 's#.*/##' | grep 'up.sql$' | sort | tail -1)"
