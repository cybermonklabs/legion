#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly; W=$(mktemp -d); export W
cd packages/daemon/internal/daemon; go test -c -o $W/head . || exit 9
python3 - <<'P'
p='owner_steps_rig_test.go'; s=open(p).read()
def r(a,b):
    global s
    assert s.count(a)==1,a; s=s.replace(a,b)
r('		return engine.StartPromotedArchitect(ctx, tx, issue)\n','		return nil\n'); r('	engine := workflow.New(r.records, engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)\n','')
r('	"github.com/sjawhar/legion/daemon/internal/workflow"\n',''); r('	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"\n','')
open(p,'w').write(s)
P
go test -c -o $W/base . || exit 9; echo "== built"
one() { timeout 420 $W/$1 -test.run "^$2\$" -test.timeout 400s -test.v > $W/o 2>&1; echo "RF $1 $2 try $3 exit $?"; grep -aE '^\s+[a-z_]+_test\.go:[0-9]+: ' $W/o | grep -avE 'no route for|answered|healthz|the prompts|rig saw|log:|testnats' | tail -2 | cut -c1-420 | sed "s/^/   WHY $1 /"; }
for n in 1 2 3; do one head TestTheDaemonStopsItsTaskConfirmationBeforeClosingItsStore $n; done
for t in TestAStoppedTreeStaysStoppedAcrossARestartAndItsRootsResumeUntilEachIssuesOwnTodo TestTheAskOfAWorkerWithNoTaskIsAnsweredWhileAnotherWorkerOfItsIssueWaits TestTheTesterReturnsOnlyFailedInputsAndReattestsTheJoinedHead; do for b in base head; do one $b $t 1; done; done; echo "== end"
