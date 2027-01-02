#!/bin/bash
# head13.sh <worktree>: what the reader of the carry list named, at the worktree's head
cd $TMPDIR/t2; W=$1; P=$W/packages/envoy; D=$P/internal/dispatch; unset -f go; export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
echo "## head $(git -C $W rev-parse HEAD)"
clean(){ git -C $W checkout -q -- packages; }
gt(){ (cd $P && go test -count=1 -v -tags=testhooks -run "$2" ./$1/ 2>&1 | sed 's/^\x16//' | grep -aE "^(--- (PASS|FAIL)|ok|FAIL)|has no line|declares no link|no tests to run" | sed 's/Look there first.*//' | cut -c1-260); }
clean; git -C $W status --short | grep -v node_modules
echo "## openers (wanted: three failures that name node/courier)"
O=$D/store/zz_plant_openers_test.go; cp reader/pod-openers_test.go.txt $O; gt internal/dispatch/store '^TestPlant(Empty|Isolated|Step)$'; rm -f $O
R='^TestEachLinkOfTheWorkRecordsIsADeclaredLink$'; G='^TestEveryDeclaredKindSaysWhatItIs$'
put(){ python3 -I - "$1" "$2" "$3" <<'X'
import sys
p,a,b=sys.argv[1:]; t=open(p).read(); L=t.split('\n'); i=[k for k,l in enumerate(L) if l.startswith(a)]; assert len(i)==1,(a,len(i)); L.insert(i[0]+1,b); open(p,'w').write('\n'.join(L))
X
}
echo "## a link of the work records that nothing declares (wanted: refused by graph-kinds)"
put $D/workflowstore/workflowstore.go $'\tRelationReports = ' $'\tRelationEscortedBy = "escorted_by"'; gt checks/graph-kinds "$R"
echo "## declared, and no line (wanted: refused by graphstore)"
put $D/graphstore/kinds.go $'\tLinkConstrainedBy ' $'\tLinkEscortedBy = declareLink("escorted_by")'; gt checks/graph-kinds "$R"; gt internal/dispatch/graphstore "$G"
echo "## declared, with its line (wanted: both pass)"
put $D/statements/kinds.txt 'link/followed_by ' 'link/escorted_by link | an issue has this session walk beside it | nearest link/followed_by: that one is for the news of a question'; sort -c /dev/null; gt checks/graph-kinds "$R"; gt internal/dispatch/graphstore "$G"; (cd $P && go test -count=1 ./internal/dispatch/statements/ 2>&1 | sed 's/^\x16//' | cut -c1-240 | head -4); clean
echo "## commands (wanted: each passes)"
bt(){ (cd $W/packages/envoy-client && timeout 120 bun test ./src/__tests__/dispatch-command.test.ts ./src/__tests__/dispatch-command-surface.test.ts 2>&1 | sed 's/\x1b\[[0-9;]*m//g' | grep -aE "\(fail\)|^error|^ *[0-9]+ (pass|fail)" | sort -u | tr '\n' ' ' | cut -c1-260); }
echo "nothing planted: $(bt)"
for c in eighth_own eighth_near_login eighth_replaces_ended eighth_replaces_ended_copy near_close architect_own cli_branch; do git -C $W apply $PWD/work/p21/$c.patch && echo "$c: $(bt)"; clean; git -C $W clean -fdq packages/contracts/src packages/envoy-client/src packages/envoy/internal/dispatch/toolspec; done
echo "## breaks of the rule (wanted: FAIL in each but the ninth, and the control passes)"; python3 -I work/mutants.py $W 2>&1 | cut -c1-260
git -C $W status --short | grep -v node_modules
