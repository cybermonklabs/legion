package graphcensus

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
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

// The seed of TestTheObjectPassOrphanSweepReadsNoHeapRowOfGraphNodes: orphanPlanIssues issues,
// each with its node, orphanPlanDocs documents with their rows and live nodes, as this build's
// writers leave them, and orphanPlanGone document nodes stated gone with no row, as a removal
// leaves them; and orphanPlanOrphans live document nodes at an issue's address with no row behind
// them, as a removal by the release before this one leaves them. So the sweep answers the orphans
// alone, and reads every live document node to find them, as it does on a deployment that holds
// none; and the gone nodes are rows a read of the document nodes' rows reads and drops, as such a
// read drops each removed document's node on any deployment.
const (
	orphanPlanIssues  = 2000
	orphanPlanDocs    = 2
	orphanPlanGone    = 1
	orphanPlanOrphans = 5
)

// orphanPlanLimit is the limit the block-index tick sweeps with: docs' orphanedNodesSwept and one
// more, which tells the tick whether it left any.
const orphanPlanLimit = 21

// liveDocumentNodesIndex is the partial index of the live document nodes' ids (migration
// 20261207024208), which the sweep reads as an index-only scan and the control drops.
const liveDocumentNodesIndex = "graph_nodes_artifact_live"

// TestTheObjectPassOrphanSweepReadsNoHeapRowOfGraphNodes holds the object pass's sweep of the
// orphaned document nodes (OrphanedDocumentNodes, which the block-index tick runs after
// WriteOwedObjectNodes on each pass) to reading graph_nodes through an index-only scan of
// graph_nodes_artifact_live alone, which fetches no row from the table: at production-10x, the
// sweep read each of 222,360 document nodes' rows to test its state, 0.361 s to 3.874 s by what
// was in memory, and through the index-only scan 0.094 s to 0.119 s. Any other read of graph_nodes
// - an index scan of graph_nodes_pkey, whose key is (kind, id), a sequential or a bitmap heap scan,
// or an index-only scan that fetched rows from the table - reads the nodes' rows and fails, naming
// the read.
//
// The seed is read first, through the sweep itself on a transaction that keeps the statement it
// sent (explaintest.RecordedTx), and it must answer the seed's orphans, so the plans below are of
// the statement the sweep builds and of a read that finds rows. graph_nodes is vacuumed until
// every page of it is all-visible, as autovacuum keeps a table that is written, since an
// index-only scan reads the visibility map in place of the table and fetches a row only from a
// page the map does not mark. Then, with hash and merge joins off and under each plan-cache mode,
// the statement is explained from its start, as the tick runs it, and every read of graph_nodes in
// the analyzed plan must be such an index-only scan, and one of them must run. The control is the
// same statement with graph_nodes_artifact_live dropped inside the explaining transaction, as the
// database stood before its migration: it must plan, run, and fail the check under both modes with
// a read of the nodes' rows that ran.
func TestTheObjectPassOrphanSweepReadsNoHeapRowOfGraphNodes(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	orphans := seedOrphanPlan(t, database)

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
	if !slices.Equal(orphaned, orphans) {
		t.Fatalf("the sweep answered %q, want the %d orphans the seed wrote, %q, so the plans below would be of a read that finds other nodes",
			orphaned, len(orphans), orphans)
	}
	statement := recorded.Holding(t, "from graph_nodes n")

	dropped := []explaintest.Statement{{SQL: "drop index if exists " + liveDocumentNodesIndex}}
	// Every transaction a plan is read in runs under the shared wait's bound: the control's drop
	// index waits for every lock on graph_nodes, and one held for ever fails it there.
	ctx = testwait.Context(t)
	for _, mode := range explaintest.PlanCacheModes {
		reads := sweepReads(t, explaintest.ExplainAfter(t, ctx, pool, nil, statement, mode, "json"))
		switch {
		case len(reads.rows) > 0:
			t.Errorf("the orphan sweep under %s reads graph_nodes rows from the table:\n  %s\nplan:\n%s", mode,
				strings.Join(reads.rows, "\n  "), explaintest.ExplainAfter(t, ctx, pool, nil, statement, mode, "text"))
		case reads.indexOnlyLoops == 0:
			t.Errorf("the orphan sweep under %s runs no index-only scan of %s, so the check holds of nothing:\n%s", mode,
				liveDocumentNodesIndex, explaintest.ExplainAfter(t, ctx, pool, nil, statement, mode, "text"))
		default:
			t.Logf("the orphan sweep under %s:\n  %s", mode, strings.Join(reads.indexOnly, "\n  "))
		}

		control := sweepReads(t, explaintest.ExplainAfter(t, ctx, pool, dropped, statement, mode, "json"))
		if control.rowsLoops == 0 {
			t.Errorf("the orphan sweep with %s dropped, the control, runs no read of graph_nodes rows under %s, so the check cannot tell a read of the nodes' rows from an index-only scan:\n%s",
				liveDocumentNodesIndex, mode, explaintest.ExplainAfter(t, ctx, pool, dropped, statement, mode, "text"))
		} else {
			t.Logf("the orphan sweep with %s dropped under %s fails the check, as the control must:\n  %s", liveDocumentNodesIndex, mode,
				strings.Join(control.rows, "\n  "))
		}
	}
}

// nodeReads is what sweepReads found of a plan's reads of graph_nodes: each index-only scan of
// graph_nodes_artifact_live that fetched no row from the table (indexOnly) and each other read,
// which reads the nodes' rows (rows), as a failure or a log names it, and how many times the reads
// of each ran in all.
type nodeReads struct {
	indexOnly, rows           []string
	indexOnlyLoops, rowsLoops float64
}

// sweepReads judges every node of plan, one "Plan" node of EXPLAIN (ANALYZE, FORMAT JSON), that
// reads graph_nodes: an Index Only Scan of graph_nodes_artifact_live with no heap fetch reads no
// row of the table; anything else - a scan of another index, a sequential or a bitmap heap scan,
// or an index-only scan that fetched rows from the table - reads the nodes' rows.
func sweepReads(t *testing.T, plan json.RawMessage) nodeReads {
	t.Helper()
	var reads nodeReads
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "graph_nodes" {
			continue
		}
		read := fmt.Sprintf("%s ran %.0f time(s), %.0f row(s) and %.0f removed by its filter each", node, node.Loops, node.Rows, node.RowsRemovedByFilter)
		if node.Type == "Index Only Scan" {
			read += fmt.Sprintf(", %.0f fetched from the table", node.HeapFetches)
		}
		if node.Type == "Index Only Scan" && node.Index == liveDocumentNodesIndex && node.HeapFetches == 0 {
			reads.indexOnly = append(reads.indexOnly, read)
			reads.indexOnlyLoops += node.Loops
			continue
		}
		reads.rows = append(reads.rows, read+": the sweep reads graph_nodes rows from the table, not "+liveDocumentNodesIndex+" alone")
		reads.rowsLoops += node.Loops
	}
	return reads
}

// seedOrphanPlan writes the seed TestTheObjectPassOrphanSweepReadsNoHeapRowOfGraphNodes reads (the
// constants above say what it holds), analyzes the tables the sweep plans over, and vacuums
// graph_nodes until each of its pages is all-visible (vacuumUntilAllVisible). The nodes go in
// before the rows that name them, as every writer of this build writes them. It answers the
// orphans' addresses in address order, as the sweep answers them.
func seedOrphanPlan(t *testing.T, database *store.Store) []string {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var nodes []graphstore.Node
	var orphans []string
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
		if issue <= orphanPlanOrphans {
			orphan := graphstore.ArtifactRefKey(key, "OPO", "", "orphan")
			nodes = append(nodes, graphstore.ArtifactNode(orphan, "OPO", "", alice, at))
			orphans = append(orphans, orphan)
		}
	}
	slices.Sort(orphans)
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
	if _, err := database.Pool.Exec(ctx, `analyze issues, artifacts`); err != nil {
		t.Fatalf("analyze the seeded tables: %v", err)
	}
	vacuumUntilAllVisible(t, database.Pool, "graph_nodes")
	return orphans
}

// vacuumUntilAllVisible vacuums and analyzes table, as autovacuum keeps a table that is written,
// until pg_class counts every page of it all-visible in the visibility map, which an index-only
// scan reads in place of the table. One vacuum can leave a page unmarked while another test's
// transaction on the same server is still open (it then cannot judge the page's rows visible to
// every transaction), so the vacuum runs again until every page is marked.
//
// A vacuum marks a page all-visible only where each row's committed hint is set, and the hint of a
// row whose transaction committed asynchronously waits for that commit to be flushed, as the test
// servers' synchronous_commit off leaves the seed's writes for a moment. A synchronous commit
// flushes the log past every commit before it, but only where its transaction wrote to the log: a
// temporary table's catalog rows are such a write, and the commit drops the table
// (delivery's requireTheNamedJobsReadIsIndexOnly).
func vacuumUntilAllVisible(t *testing.T, pool *store.Pool, table string) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the synchronous commit: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{`set local synchronous_commit = on`, `create temporary table log_flush () on commit drop`} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit synchronously: %v", err)
	}
	testwait.Until(t, "every page of "+table+" all-visible", func() (string, bool) {
		if _, err := pool.Exec(ctx, `vacuum (freeze, analyze) `+table); err != nil {
			t.Fatalf("vacuum %s: %v", table, err)
		}
		var pages, visible int
		if err := pool.QueryRow(ctx, `select relpages, relallvisible from pg_class where oid = $1::regclass`, table).Scan(&pages, &visible); err != nil {
			t.Fatalf("read the visibility of %s: %v", table, err)
		}
		return fmt.Sprintf("%d of %d pages all-visible", visible, pages), pages > 0 && pages == visible
	})
}
