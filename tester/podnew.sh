#!/bin/bash
# podnew.sh <worktree> <commit>: openers, a new link of the work records, the breaks of the rule, the helper; puts files back by hand, since git is slow there
cd $TMPDIR/t2; W=$1; N=$2; P=$W/packages/envoy; D=$P/internal/dispatch; B=$TMPDIR/t2/up/back; unset -f go; export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
git -C $W checkout -q -f --detach $N; echo "## head $(git -C $W rev-parse HEAD)"
F="workflowstore/workflowstore.go graphstore/kinds.go statements/kinds.txt store/row_security_helpers_test.go store/other_tasks_give_way_test.go store/retired_indexes_hooks_test.go store/type_statements_test.go statements/kinds.go"
rm -rf $B; for f in $F; do mkdir -p $B/$(dirname $f); git -C clone show $N:packages/envoy/internal/dispatch/$f > $B/$f; cmp $B/$f $D/$f || echo "DIFFERS $f"; done
back(){ for f in $F; do cp $B/$f $D/$f; done; }
gt(){ (cd $P && go test -count=1 -v -tags=testhooks -run "$2" ./$1/ 2>&1 | sed 's/^\x16//' | grep -aE "^(--- (PASS|FAIL)|ok|FAIL)|has no line|declares no link|no tests to run|out of order|is only a kind" | sed 's/Look there first.*//' | cut -c1-260); }
put(){ python3 -I - "$1" "$2" "$3" "$4" <<'X'
import sys
p,a,b,w=sys.argv[1:]; L=open(p).read().split('\n'); i=[k for k,l in enumerate(L) if l.startswith(a)]; assert len(i)==1,(a,len(i)); L.insert(i[0]+(w=='after'),b); open(p,'w').write('\n'.join(L))
X
}
echo "## openers (wanted: three failures that name node/courier)"
O=$D/store/zz_plant_openers_test.go; cp reader/pod-openers_test.go.txt $O; gt internal/dispatch/store '^TestPlant(Empty|Isolated|Step)$'; rm -f $O
R='^TestEachLinkOfTheWorkRecordsIsADeclaredLink$'; G='^TestEveryDeclaredKindSaysWhatItIs$'
echo "## a link of the work records that nothing declares (wanted: refused by graph-kinds)"
put $D/workflowstore/workflowstore.go $'\tRelationReports = ' $'\tRelationEscortedBy = "escorted_by"' after; gt checks/graph-kinds "$R"
echo "## declared, and no line (wanted: graph-kinds passes, refused by graphstore)"
put $D/graphstore/kinds.go $'\tLinkConstrainedBy ' $'\tLinkEscortedBy = declareLink("escorted_by")' after; gt checks/graph-kinds "$R"; gt internal/dispatch/graphstore "$G"
echo "## declared, with its line in its place (wanted: all three pass)"
put $D/statements/kinds.txt 'link/followed_by ' 'link/escorted_by link | an issue has this session walk beside it | nearest link/followed_by: that one is for the news of a question' before; gt checks/graph-kinds "$R"; gt internal/dispatch/graphstore "$G"; gt internal/dispatch/statements .; back
echo "## breaks of the rule (wanted: FAIL in each but the ninth, and the control passes)"; python3 -I work/mutants2.py $W 2>&1 | cut -c1-260; back
mkdir -p up; cp $B/store/row_security_helpers_test.go up/rsh.go; cp $B/store/other_tasks_give_way_test.go up/other.go; cp $B/store/retired_indexes_hooks_test.go up/retired.go
echo "## helper"; work/helper2.sh $W 2>&1 | cut -c1-230; back
echo "## end"; for f in $F; do cmp $B/$f $D/$f; done
