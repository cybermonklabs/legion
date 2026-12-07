package graphcensus

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The seed of TestTheObjectPassOrphanSweepReadsTheQueueAlone: orphanPlanIssues issues, each with
// its node, orphanPlanDocs documents with their rows and live nodes, as this build's writers leave
// them, and orphanPlanGone document nodes stated gone with no row, as this build's removal leaves
// them, which owes the sweep nothing. So the store owes the sweep nothing, and a read of every live
// document node reads a table the size of the seed to find that.
const (
	orphanPlanIssues = 1000
	orphanPlanDocs   = 2
	orphanPlanGone   = 1
)

// orphanPlanLimit is the limit the block-index tick sweeps with: docs' orphanedNodesSwept and one
// more, which tells the tick whether it left any.
const orphanPlanLimit = 21

// orphanQueue is the table the sweep reads the addresses it owes a read from (migration
// 20261207024210).
const orphanQueue = "document_nodes_owed"

// TestTheObjectPassOrphanSweepReadsTheQueueAlone holds the object pass's sweep of the orphaned
// document nodes (OrphanedDocumentNodes, which the block-index tick runs after
// WriteOwedObjectNodes on each pass), with nothing owed, to reading document_nodes_owed alone and
// no row or index of graph_nodes: through graph_nodes_pkey, reading every live document node, the
// sweep took 1,254.574 ms at a real server start on production-10x with no orphan to find. Any read
// that runs of another relation - graph_nodes through any of its indexes, or artifacts and issues,
// which the probe of a queued address reads - fails, naming the read. A node the analyzed plan
// shows as never executed reads nothing, so only the nodes that ran are judged.
//
// The seed is read first, through the sweep itself on a transaction that keeps every statement it
// sent (explaintest.RecordedTx), and it must answer no orphan, so the plans below are of the
// statements the sweep builds over a store that owes it nothing. Then, with hash and merge joins
// off and under each plan-cache mode, each statement is explained from its start, as the tick runs
// it. The control is the sweep's read of every live document node, by the predicate the sweep
// tests (orphanedDocumentNode): it must plan, run, and fail the check under both modes.
func TestTheObjectPassOrphanSweepReadsTheQueueAlone(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	seedOrphanPlan(t, database)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the sweep's read: %v", err)
	}
	recorded := &explaintest.RecordedTx{Tx: tx}
	orphaned, err := OrphanedDocumentNodes(ctx, recorded, orphanPlanLimit)
	if rollback := tx.Rollback(ctx); rollback != nil {
		t.Fatalf("roll back the sweep's read: %v", rollback)
	}
	if err != nil {
		t.Fatalf("sweep the orphaned document nodes: %v", err)
	}
	if len(orphaned) != 0 {
		t.Fatalf("the sweep answered %q over a store that owes it nothing, so the plans below would be of a read that finds orphans", orphaned)
	}
	if len(recorded.Sent) == 0 {
		t.Fatal("the sweep sent no statement, so the check holds of nothing")
	}

	control := explaintest.Statement{SQL: `
		select n.id from graph_nodes n
		where n.kind = '` + graphstore.KindArtifact + `' and ` + orphanedDocumentNode("n") + `
		order by n.id
		limit $1
	`, Args: []any{orphanPlanLimit}}
	// Every transaction a plan is read in runs under the shared wait's bound.
	ctx = testwait.Context(t)
	for _, mode := range explaintest.PlanCacheModes {
		for index, statement := range recorded.Sent {
			subject := fmt.Sprintf("statement %d of the orphan sweep under %s", index+1, mode)
			plan := explaintest.ExplainAfter(t, ctx, pool, nil, statement, mode, "json")
			requireTheQueueAlone(t, subject, plan)
			t.Logf("%s:\n%s", subject, explaintest.Outline(t, plan))
		}
		subject := "the read of every live document node under " + mode
		plan := explaintest.ExplainAfter(t, ctx, pool, nil, control, mode, "json")
		explaintest.RequireControlFails(t, subject, "the control", "a read of the queue alone from a read of the document nodes", plan,
			func(t testing.TB) { requireTheQueueAlone(t, subject, plan) })
	}
}

// requireTheQueueAlone fails t, through Errorf, for each node of plan, one "Plan" node of EXPLAIN
// (ANALYZE, FORMAT JSON), that ran and reads any relation but document_nodes_owed, a Bitmap Index
// Scan read as its bitmap heap scan's relation (explaintest.ScanReads), and where no node that ran
// reads document_nodes_owed, since the check then holds of nothing. A node that never ran (0 loops)
// reads nothing.
func requireTheQueueAlone(t testing.TB, subject string, plan json.RawMessage) {
	t.Helper()
	queued := 0.0
	for _, read := range explaintest.ScanReads(t, plan) {
		switch {
		case read.Node.Loops == 0:
			continue
		case read.Relation == orphanQueue:
			queued += read.Node.Loops
			continue
		}
		t.Errorf("%s runs %s %.0f time(s), a read of %s: with nothing owed the sweep reads %s alone, and no row or index of graph_nodes\nplan:\n%s",
			subject, read.Node, read.Node.Loops, read.Relation, orphanQueue, explaintest.Outline(t, plan))
	}
	if queued == 0 {
		t.Errorf("%s runs no read of %s, so the check holds of nothing\nplan:\n%s", subject, orphanQueue, explaintest.Outline(t, plan))
	}
}

// seedOrphanPlan writes the seed TestTheObjectPassOrphanSweepReadsTheQueueAlone reads (the
// constants above say what it holds) and analyzes the tables the sweep plans over. The nodes go in
// before the rows that name them, as every writer of this build writes them.
func seedOrphanPlan(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var nodes []graphstore.Node
	for issue := 1; issue <= orphanPlanIssues; issue++ {
		key := fmt.Sprintf("OPO-%d", issue)
		nodes = append(nodes, graphstore.IssueNode(key, "OPO", alice, at))
		for doc := 1; doc <= orphanPlanDocs; doc++ {
			nodes = append(nodes, graphstore.ArtifactNode(graphstore.ArtifactRefKey(key, "OPO", "", fmt.Sprintf("doc-%d", doc)), "OPO", "", alice, at))
		}
		for doc := 1; doc <= orphanPlanGone; doc++ {
			gone := graphstore.ArtifactNode(graphstore.ArtifactRefKey(key, "OPO", "", fmt.Sprintf("gone-%d", doc)), "OPO", "", alice, at)
			gone.State = graphstore.StateGone
			nodes = append(nodes, gone)
		}
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('OPO', 'Object pass orphans', 'alice')`); err != nil {
			return fmt.Errorf("seed project OPO: %w", err)
		}
		if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
			return fmt.Errorf("write the nodes: %w", err)
		}
		for _, step := range []struct {
			what, sql string
			args      []any
		}{{
			what: "seed the issues that name their node",
			sql: `insert into issues (key, project_key, number, title, created_by, rank, node_kind, node_address)
				select 'OPO-' || i, 'OPO', i, 'Issue ' || i, '{"kind":"user","id":"alice"}', 'U', $2, 'OPO-' || i
				from generate_series(1, $1::int) i`,
			args: []any{orphanPlanIssues, graphstore.KindIssue},
		}, {
			what: "seed the documents that name their node",
			sql: `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, node_kind, node_address)
				select 'OPO-' || i, 'OPO', 'doc-' || k, 'doc-' || k || '.md', 'doc', false, '{"kind":"user","id":"alice"}', $3,
				       'OPO-' || i || '/doc-' || k
				from generate_series(1, $1::int) i cross join generate_series(1, $2::int) k`,
			args: []any{orphanPlanIssues, orphanPlanDocs, graphstore.KindArtifact},
		}} {
			if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
				return fmt.Errorf("%s: %w", step.what, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze issues, artifacts, graph_nodes, `+orphanQueue); err != nil {
		t.Fatalf("analyze the seeded tables: %v", err)
	}
}
