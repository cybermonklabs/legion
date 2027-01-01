package workflowstore

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func TestTheLaunchesOfASessionAreFoundByTheirIndex(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	recorded := &explaintest.RecordedTx{Tx: tx}
	if _, err := SessionTaskLaunches(ctx, recorded, "worker"); err != nil || len(recorded.Sent) != 1 {
		t.Fatalf("the read of a session's launches sent %d statements, want one: %v", len(recorded.Sent), err)
	}
	read := recorded.Sent[0]
	plan := explaintest.AnalyzedPlanUnder(t, ctx, pool, read.SQL, []string{"set local enable_seqscan = off"}, read.Args...)
	explaintest.NewIndexKeys(pool).RequireIndexKeyed(t, plan, "workflow_run_launches_by_session", "the launches of a session", explaintest.CondRequired)
}
