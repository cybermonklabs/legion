package graphcensus

import (
	"context"
	"encoding/json"
	"fmt"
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

// The seed of TestTheObjectPassReadsNoIssueOrDocumentWhole: wholePlanIssues issues, each with
// wholePlanDocs documents a removal can take, every one of which holds its node and names it on
// its row, as this build's writers leave them; and wholePlanOwed issues and wholePlanOwed
// documents with no node and no marker, as a build before this one leaves them. So a pass reads
// the owed rows alone, and a read that tests every row reads a table the size of the seed: some
// hundred pages of each, so that reading one whole costs the planner more than a probe of a
// partial index, as it does on any deployment's tables (at 400 issues, 13 pages, a custom plan
// read the issues whole even with the index there).
const (
	wholePlanIssues = 3000
	wholePlanDocs   = 1
	wholePlanOwed   = 5
)

// nullMarkerIndexes are the partial indexes on null markers (migrations 20261207024206 and
// 20261207024207), by the table each keys.
var nullMarkerIndexes = map[string]string{"issues": "issues_node_unmarked", "artifacts": "artifacts_node_unmarked"}

// TestTheObjectPassReadsNoIssueOrDocumentWhole holds the two reads of WriteOwedObjectNodes that
// find the issues and the documents owed a node (the issue and the artifact reads of objectKinds,
// which readObjectNodes runs) to reading issues and artifacts through their partial index on null
// markers (nullMarkerIndexes) alone, so a pass reads the rows that name no node and no row this
// build's writers or an earlier pass marked: at production-10x, a pass with nothing to write took
// 1.617 s testing each of 219,781 issues and 222,360 documents for its node. A Seq Scan of either
// table, or a scan of any other of its indexes - the walk's `key > $1` from the start of the key
// keys a scan of the primary key to every row - reads the table whole and fails, naming the read.
// The orphan sweep (OrphanedDocumentNodes) may still read artifacts whole: it is no read of the
// rows owed a node.
//
// The seed is read first, and each read must answer the owed rows, wholePlanOwed of each kind, so
// the plans below are of reads that find rows. Then, with hash and merge joins off and under each
// plan-cache mode, each read is explained from its start, as readObjectNodes runs it, and every
// read of its table in the analyzed plan must read it through the table's partial index on null
// markers (tableReads), and one of them must run. The control is the same read with both partial
// indexes dropped inside the explaining transaction, as the database stood before their
// migrations: it must plan, run, and fail the check under both modes with a whole read that ran.
func TestTheObjectPassReadsNoIssueOrDocumentWhole(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	seedWholePlan(t, database)

	var dropped []explaintest.Statement
	for _, index := range nullMarkerIndexes {
		dropped = append(dropped, explaintest.Statement{SQL: "drop index if exists " + index})
	}
	// Every transaction a plan is read in runs under the shared wait's bound: the control's drop
	// index waits for every lock on the table, and one held for ever fails it there.
	ctx = testwait.Context(t)
	for _, read := range []struct {
		name, table string
		kind        objectKind
	}{
		{"the issue read", "issues", objectKindOf(t, graphstore.KindIssue)},
		{"the document read", "artifacts", objectKindOf(t, graphstore.KindArtifact)},
	} {
		nodes, err := readObjectNodes(ctx, database, read.kind.kind, read.kind.read, read.kind.start, backfillBatch)
		if err != nil {
			t.Fatalf("read the first batch of %s: %v", read.name, err)
		}
		if len(nodes) != wholePlanOwed {
			t.Fatalf("%s answered %d row(s) owed a node, want the %d the seed wrote with none, so the plans below would be of a read that finds other rows",
				read.name, len(nodes), wholePlanOwed)
		}
		index := nullMarkerIndexes[read.table]
		statement := explaintest.Statement{SQL: read.kind.read, Args: []any{read.kind.start, backfillBatch}}
		for _, mode := range explaintest.PlanCacheModes {
			reads := tableReads(t, explaintest.ExplainAfter(t, ctx, pool, nil, statement, mode, "json"), read.table, index)
			switch {
			case len(reads.whole) > 0:
				t.Errorf("%s of WriteOwedObjectNodes under %s reads %s whole:\n  %s\nplan:\n%s", read.name, mode, read.table,
					strings.Join(reads.whole, "\n  "), explaintest.ExplainAfter(t, ctx, pool, nil, statement, mode, "text"))
			case reads.indexedLoops == 0:
				t.Errorf("%s of WriteOwedObjectNodes under %s runs no read of %s through %s, so the check holds of nothing:\n%s",
					read.name, mode, read.table, index, explaintest.ExplainAfter(t, ctx, pool, nil, statement, mode, "text"))
			default:
				t.Logf("%s under %s:\n  %s", read.name, mode, strings.Join(reads.indexed, "\n  "))
			}

			control := tableReads(t, explaintest.ExplainAfter(t, ctx, pool, dropped, statement, mode, "json"), read.table, index)
			if control.wholeLoops == 0 {
				t.Errorf("%s with the partial indexes on null markers dropped, the control, runs no whole read of %s under %s, so the check cannot tell a read of the table whole from a read of its rows that name no node:\n%s",
					read.name, read.table, mode, explaintest.ExplainAfter(t, ctx, pool, dropped, statement, mode, "text"))
			} else {
				t.Logf("%s with the partial indexes on null markers dropped under %s fails the check, as the control must:\n  %s",
					read.name, mode, strings.Join(control.whole, "\n  "))
			}
		}
	}
}

// markerReads is what tableReads found of a plan's reads of one table: each read through the
// table's partial index on null markers (indexed) and each other read (whole), as a failure or a
// log names it, and how many times the reads of each ran in all.
type markerReads struct {
	indexed, whole           []string
	indexedLoops, wholeLoops float64
}

// tableReads judges every node of plan, one "Plan" node of EXPLAIN (ANALYZE, FORMAT JSON), that
// reads table, as relationReadsWhere walks them: an index scan or an index-only scan of index, or
// a bitmap heap scan whose bitmap is one Bitmap Index Scan of index, reads the rows that name no
// node; anything else - a sequential scan, or a scan of another index of the table - reads the
// table whole.
func tableReads(t *testing.T, plan json.RawMessage, table, index string) markerReads {
	t.Helper()
	var reads markerReads
	bitmaps := explaintest.BitmapHeapScans(t, plan, table)
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != table {
			continue
		}
		read := fmt.Sprintf("%s ran %.0f time(s), %.0f row(s) and %.0f removed by its filter each", node, node.Loops, node.Rows, node.RowsRemovedByFilter)
		through := (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == index
		if node.Type == "Bitmap Heap Scan" {
			scan := bitmaps[0]
			bitmaps = bitmaps[1:]
			through = scan.Bitmap.Type == "Bitmap Index Scan" && len(scan.BitmapIndexScans) == 1 && scan.BitmapIndexScans[0].Index == index
			if len(scan.BitmapIndexScans) > 0 {
				read += " through " + scan.BitmapIndexScans[0].Index
			}
		}
		if !through {
			reads.whole = append(reads.whole, read+": "+table+" is read whole, not through "+index)
			reads.wholeLoops += node.Loops
			continue
		}
		reads.indexed = append(reads.indexed, read)
		reads.indexedLoops += node.Loops
	}
	return reads
}

// seedWholePlan writes the seed TestTheObjectPassReadsNoIssueOrDocumentWhole reads (the constants
// above say what it holds) and analyzes the tables its reads plan over. The marked rows' nodes
// go in before the rows that name them, as every writer of this build writes them.
func seedWholePlan(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	var nodes []graphstore.Node
	for issue := 1; issue <= wholePlanIssues; issue++ {
		key := fmt.Sprintf("OPW-%d", issue)
		nodes = append(nodes, graphstore.IssueNode(key, "OPW", alice, at))
		for doc := 1; doc <= wholePlanDocs; doc++ {
			nodes = append(nodes, graphstore.ArtifactNode(graphstore.ArtifactRefKey(key, "OPW", "", fmt.Sprintf("doc-%d", doc)), "OPW", "", alice, at))
		}
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('OPW', 'Object pass whole reads', 'alice')`); err != nil {
			return fmt.Errorf("seed project OPW: %w", err)
		}
		if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
			return fmt.Errorf("write the marked rows' nodes: %w", err)
		}
		for _, step := range []struct {
			what, sql string
			args      []any
		}{{
			what: "seed the issues that name their node",
			sql: `insert into issues (key, project_key, number, title, created_by, rank, node_kind, node_address)
				select 'OPW-' || i, 'OPW', i, 'Issue ' || i, '{"kind":"user","id":"alice"}', 'U', $2, 'OPW-' || i
				from generate_series(1, $1::int) i`,
			args: []any{wholePlanIssues, graphstore.KindIssue},
		}, {
			what: "seed the issues a build before this one wrote, with no node",
			sql: `insert into issues (key, project_key, number, title, created_by, rank)
				select 'OPW-' || i, 'OPW', i, 'Issue ' || i, '{"kind":"user","id":"alice"}', 'U'
				from generate_series($1::int + 1, $1::int + $2::int) i`,
			args: []any{wholePlanIssues, wholePlanOwed},
		}, {
			what: "seed the documents that name their node",
			sql: `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, node_kind, node_address)
				select 'OPW-' || i, 'OPW', 'doc-' || k, 'doc-' || k || '.md', 'doc', false, '{"kind":"user","id":"alice"}', $3,
				       'OPW-' || i || '/doc-' || k
				from generate_series(1, $1::int) i cross join generate_series(1, $2::int) k`,
			args: []any{wholePlanIssues, wholePlanDocs, graphstore.KindArtifact},
		}, {
			what: "seed the documents a build before this one wrote, with no node",
			sql: `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				select 'OPW-' || i, 'OPW', 'owed', 'owed.md', 'doc', false, '{"kind":"user","id":"alice"}'
				from generate_series(1, $1::int) i`,
			args: []any{wholePlanOwed},
		}} {
			if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
				return fmt.Errorf("%s: %w", step.what, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze issues, artifacts, artifact_retirements, events, graph_nodes, graph_tuples`); err != nil {
		t.Fatalf("analyze the seeded tables: %v", err)
	}
}
