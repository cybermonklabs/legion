package graphcensus

import (
	"context"
	"io"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

func TestIssueLinkBackfillTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedPreStoreDocument(t, database, "only")
	if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank) values ('CORE-2', 'CORE', 2, 'A dependency', '{"kind":"user","id":"alice"}', 'V')`); err != nil {
		t.Fatal(err)
	}
	if _, err := Backfill(ctx, database, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ('CORE-1', 'blocked_by', 'CORE-2')`); err != nil {
		t.Fatal(err)
	}
	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{
		Name: "the dependency's issue owner", Step: lockstep.StepOwner, Taken: true,
		Statement: lockstep.OwnerLockStatement, Unlocked: []string{"graph_nodes", "graph_tuples"},
	}, store.IssueOwner("CORE-1"))
	node := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the existing issue node", Step: lockstep.StepNode},
		`select 1 from graph_nodes where kind = 'issue' and id = 'CORE-1' for no key update`)
	tuples := &lockstep.Hold{Name: "the needs append", Step: lockstep.StepTuple, Taken: true, Statement: "insert into graph_tuples"}
	lockstep.Begin(t, database, tuples)
	if _, err := tuples.Tx.Exec(ctx, `lock table graph_tuples in share mode`); err != nil {
		t.Fatal(err)
	}
	row := lockstep.HoldRow(t, database, &lockstep.Hold{
		Name: "the dependency's marker", Step: lockstep.StepProjection, Taken: true, Statement: "update issue_links l set node_kind",
	}, `select 1 from issue_links where issue_key = 'CORE-1' and kind = 'blocked_by' and target_key = 'CORE-2' for update`)
	project := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the project row", Step: lockstep.StepEvent},
		`select 1 from projects where key = 'CORE' for update`)
	report := followTheBackfill(t, database, "writeIssueLinkBatch", []*lockstep.Hold{owner, node, tuples, row, project})
	if done := reportedKind(t, report, "issue_link"); done.Rows != 1 || done.Tuples != 1 || !done.Complete {
		t.Fatalf("dependency backfill = %+v", done)
	}
	var marked bool
	if err := database.Pool.QueryRow(ctx, `select node_kind = 'issue' and node_address = issue_key from issue_links where issue_key = 'CORE-1'`).Scan(&marked); err != nil || !marked {
		t.Fatalf("dependency marker=%t, err=%v", marked, err)
	}
	beforeNodes, beforeTuples := storeSize(t, database)
	if _, err := Backfill(ctx, database, io.Discard); err != nil {
		t.Fatal(err)
	}
	if nodes, tuples := storeSize(t, database); nodes != beforeNodes || tuples != beforeTuples {
		t.Fatalf("a second backfill wrote graph facts: (%d,%d) -> (%d,%d)", beforeNodes, beforeTuples, nodes, tuples)
	}
}
