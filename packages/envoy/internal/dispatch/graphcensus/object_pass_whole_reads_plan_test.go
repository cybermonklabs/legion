package graphcensus

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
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
// wholePlanDocs documents a removal can take, every one of which holds its node, written before
// its row as this build's writers write them, so no insert queued a row. So the store owes the pass
// nothing, and a read that tests every row reads a table the size of the seed: some hundred pages
// of each, so that reading one whole costs the planner more than a read of the empty queue.
const (
	wholePlanIssues = 3000
	wholePlanDocs   = 1
)

// objectQueue is the table the pass reads the issues and documents owed a node from (migration
// 20261208100000).
const objectQueue = "object_nodes_owed"

// TestTheObjectPassReadsNoIssueOrDocumentWhole holds WriteOwedObjectNodes, with nothing owed,
// to reading object_nodes_owed alone of the issues and the documents: no read of issues or
// artifacts runs in any statement it sends. At production-10x, a pass with nothing to write took
// 1.617 s testing each of 219,781 issues and 222,360 documents for its node. Any read of issues or
// artifacts that runs - a Seq Scan, or a scan of any of their indexes - fails, naming the read; a
// node the analyzed plan shows as never executed reads nothing. The asks' and the messages' reads
// read their own tables whole, and the seed holds none of them, so their joins to issues and
// artifacts never run.
//
// The pass is run first on a store that records every statement it sends, with its arguments
// (statementRecorder), and must write and clear nothing, so the plans below are of the statements
// it sends over a store that owes it nothing. Then, with hash and merge joins off and under each
// plan-cache mode, each statement is explained from its start, as the pass runs it, and one read of
// object_nodes_owed at least must run among them. The control is the issue and the document reads
// of the releases before the queue (objectKindsBeforeQueue), which walk the two tables: each must
// plan, run, and fail the check under both modes.
func TestTheObjectPassReadsNoIssueOrDocumentWhole(t *testing.T) {
	database := storetest.Open(t)
	pool := database.Pool
	seedWholePlan(t, database)
	if queued := queuedObjects(t, database); len(queued) != 0 {
		t.Fatalf("the seed left %q in object_nodes_owed, so the store owes the pass something and the plans below are of other reads", queued)
	}

	recorder := &statementRecorder{}
	pass, err := WriteOwedObjectNodes(context.Background(), storetest.TracedStore(t, database, recorder), objectPassTestBatches)
	if err != nil || pass.Rows != 0 || pass.Cleared != 0 || pass.More || pass.Moved != nil {
		t.Fatalf("the pass over a store that owes nothing answered %+v (%v), want nothing written or cleared", pass, err)
	}
	sent := recorder.statements()
	if len(sent) == 0 {
		t.Fatal("the pass sent no statement, so the check holds of nothing")
	}

	// Every transaction a plan is read in runs under the shared wait's bound.
	ctx := testwait.Context(t)
	for _, mode := range explaintest.PlanCacheModes {
		queueReads := 0.0
		for index, statement := range sent {
			subject := fmt.Sprintf("statement %d of WriteOwedObjectNodes under %s", index+1, mode)
			plan := explaintest.ExplainAfter(t, ctx, pool, nil, statement, mode, "json")
			queueReads += requireNoObjectRowRead(t, subject, plan)
			t.Logf("%s:\n%s\n%s", subject, strings.TrimSpace(statement.SQL), explaintest.Outline(t, plan))
		}
		if queueReads == 0 {
			t.Errorf("no statement of WriteOwedObjectNodes under %s runs a read of %s, so the pass reads the issues and the documents some other way", mode, objectQueue)
		}
		for _, kind := range []string{graphstore.KindIssue, graphstore.KindArtifact} {
			read := objectKindIn(t, objectKindsBeforeQueue, kind)
			subject := fmt.Sprintf("the %s read of the releases before the queue under %s", kind, mode)
			plan := explaintest.ExplainAfter(t, ctx, pool, nil, explaintest.Statement{SQL: read.read, Args: []any{read.start, backfillBatch}}, mode, "json")
			explaintest.RequireControlFails(t, subject, "the control", "a read of the queue alone from a read of issues and artifacts whole", plan,
				func(t testing.TB) { requireNoObjectRowRead(t, subject, plan) })
		}
	}
}

// objectPassTestBatches is the block-index tick's bound of the pass's batches (docs'
// objectPassBatches), which the tick runs it with.
const objectPassTestBatches = 4

// requireNoObjectRowRead fails t, through Errorf, for each node of plan, one "Plan" node of EXPLAIN
// (ANALYZE, FORMAT JSON), that ran and reads issues or artifacts, a Bitmap Index Scan read as its
// bitmap heap scan's relation (explaintest.ScanReads), and answers how many times the plan's reads
// of object_nodes_owed ran. A node that never ran (0 loops) reads nothing.
func requireNoObjectRowRead(t testing.TB, subject string, plan json.RawMessage) float64 {
	t.Helper()
	queued := 0.0
	for _, read := range explaintest.ScanReads(t, plan) {
		switch {
		case read.Node.Loops == 0:
		case read.Relation == objectQueue:
			queued += read.Node.Loops
		case read.Relation == "issues" || read.Relation == "artifacts":
			t.Errorf("%s runs %s %.0f time(s), a read of %s whole: with nothing owed the pass reads %s alone of the issues and the documents\nplan:\n%s",
				subject, read.Node, read.Node.Loops, read.Relation, objectQueue, explaintest.Outline(t, plan))
		}
	}
	return queued
}

// objectKindIn is the object kind named kind of kinds.
func objectKindIn(t *testing.T, kinds []objectKind, kind string) objectKind {
	t.Helper()
	for _, held := range kinds {
		if held.kind == kind {
			return held
		}
	}
	t.Fatalf("the kinds hold no object kind %s", kind)
	return objectKind{}
}

// statementRecorder is a pgx tracer that keeps every statement a pool sends, with the arguments it
// bound, but the transaction control statements pgx sends of its own.
type statementRecorder struct {
	mu   sync.Mutex
	sent []explaintest.Statement
}

func (r *statementRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch strings.ToLower(strings.TrimSpace(data.SQL)) {
	case "begin", "commit", "rollback":
		return ctx
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, explaintest.Statement{SQL: data.SQL, Args: data.Args})
	return ctx
}

func (*statementRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// statements is every statement the recorder kept, in the order the pool sent them.
func (r *statementRecorder) statements() []explaintest.Statement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]explaintest.Statement(nil), r.sent...)
}

// seedWholePlan writes the seed TestTheObjectPassReadsNoIssueOrDocumentWhole reads (the
// constants above say what it holds) and analyzes the tables its reads plan over. The nodes go in
// before the rows, as every writer of this build writes them, so no insert queues its row.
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
			return fmt.Errorf("write the rows' nodes: %w", err)
		}
		for _, step := range []struct {
			what, sql string
			args      []any
		}{{
			what: "seed the issues",
			sql: `insert into issues (key, project_key, number, title, created_by, rank)
				select 'OPW-' || i, 'OPW', i, 'Issue ' || i, '{"kind":"user","id":"alice"}', 'U'
				from generate_series(1, $1::int) i`,
			args: []any{wholePlanIssues},
		}, {
			what: "seed the documents",
			sql: `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				select 'OPW-' || i, 'OPW', 'doc-' || k, 'doc-' || k || '.md', 'doc', false, '{"kind":"user","id":"alice"}'
				from generate_series(1, $1::int) i cross join generate_series(1, $2::int) k`,
			args: []any{wholePlanIssues, wholePlanDocs},
		}} {
			if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
				return fmt.Errorf("%s: %w", step.what, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze issues, artifacts, artifact_retirements, events, graph_nodes, graph_tuples, `+objectQueue); err != nil {
		t.Fatalf("analyze the seeded tables: %v", err)
	}
}
