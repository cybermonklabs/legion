package refs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The count of an issue's Referenced by list on the details surface (ReferencedByCount) reads
// block_refs for its block links by each tuple's block. Over the probe fixture
// (seedBlockRefProbe), whose issue 1,700 blocks mention, each block holding six more links among
// 3,500 other targets, every scan of block_refs that probes a tuple's block - the probe of
// graph_edges' tuple arm (projectedAlias), where the count reads that arm, and each probe of a
// tuple's writers (addressWriters, linkWriterAlias) - reads block_refs_node_address keyed by the
// block's node, none reads block_refs_to_source, and none reads more rows each time it runs than
// one block holds, in the plan Postgres builds for the statement's values and in its generic plan
// (explaintest.PlanCacheModes). A probe keyed by the tuple's target reads all N links into the
// issue for each of the N tuples into it.
func TestTheReferencedByCountReadsEachBlockLinkByItsBlock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBlockRefProbe(t, ctx, database.Pool)
	reader := referencedByReader{"alice, who reads PROBE", model.Actor{Kind: "user", ID: "alice"},
		model.Viewer{Person: "alice", Open: true, Sees: []string{"PROBE"}}}
	recorder := &statementRecorder{Queryer: database.Pool}
	count, err := ReferencedByCount(ctx, recorder, reader.who, referencedByQueryFor("PROBE-1", ReferencedByDetails, reader))
	if err != nil {
		t.Fatalf("count the list of PROBE-1: %v", err)
	}
	if count != probeIssueCiters {
		t.Fatalf("the count of PROBE-1's list is %d; the fixture's %d blocks mention it once each", count, probeIssueCiters)
	}
	if len(recorder.statements) != 1 {
		t.Fatalf("ReferencedByCount sent %d statements, want its one", len(recorder.statements))
	}
	statement := explaintest.Statement{SQL: recorder.statements[0].sql, Args: recorder.statements[0].args}
	probesBlock := func(alias string) bool {
		return projectedAlias.MatchString(alias) || linkWriterAlias.MatchString(alias)
	}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
		var probes, astray []string
		ran := false
		read := func(scan, index explaintest.Node) {
			perLoop := index.Rows + index.RowsRemovedByFilter + index.RowsRemovedByIndexRecheck
			described := fmt.Sprintf("%s for the block_refs scan %s (alias %s), %.0f loops of %.0f rows, under `%s`", index, scan.Type, scan.Alias, index.Loops, perLoop, index.IndexCond)
			probes = append(probes, described)
			ran = ran || index.Loops > 0
			if index.Index != "block_refs_node_address" || !strings.Contains(index.IndexCond, "node_address") || perLoop > 1+probeOtherLinks {
				astray = append(astray, described)
			}
		}
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation == "block_refs" && probesBlock(node.Alias) && node.Type != "Bitmap Heap Scan" {
				read(node, node)
			}
		}
		for _, scan := range explaintest.BitmapHeapScans(t, plan, "block_refs") {
			if !probesBlock(scan.Scan.Alias) {
				continue
			}
			for _, index := range scan.BitmapIndexScans {
				read(scan.Scan, index)
			}
		}
		t.Logf("under %s, the count's probes of block_refs by a tuple's block read:\n  %s", mode, strings.Join(probes, "\n  "))
		if !ran {
			t.Errorf("under %s, the count's plan runs no scan of block_refs that probes a tuple's block (alias projected or link_writer), so the test judges none:\n%s",
				mode, explaintest.Outline(t, plan))
		}
		if len(astray) > 0 {
			t.Errorf("under %s, the count probes block_refs for a tuple's block other than through block_refs_node_address keyed by the block's node, reading at most the block's %d rows:\n  %s",
				mode, 1+probeOtherLinks, strings.Join(astray, "\n  "))
		}
	}
}

// The count reads each counted block's row of document_blocks once, for the test that its loader
// answers a node and for the reader's access rule both (countedRows.condition): over the probe
// fixture (seedBlockRefProbe), counted for alice, who reads PROBE, whose access rule holds each
// source, the plan's reads of document_blocks run at most once for each of the 1,700 blocks that
// mention PROBE-1, in the plan Postgres builds for the statement's values and in its generic plan.
// With the access rule a case of its own beside the test (sourceReadable), each block's row is
// read twice. No block of the fixture is of a document that moved, so the plan never runs the
// whole read's block scope (block_scope, referencedByBlockTest), which tests the writers of every
// block row the count reads again.
func TestTheCountReadsEachBlocksRowOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBlockRefProbe(t, ctx, database.Pool)
	reader := referencedByReader{"alice, who reads PROBE", model.Actor{Kind: "user", ID: "alice"},
		model.Viewer{Person: "alice", Open: true, Sees: []string{"PROBE"}}}
	sql, args, err := referencedByCountStatement(reader.who, referencedByQueryFor("PROBE-1", ReferencedByDetails, reader))
	if err != nil {
		t.Fatalf("write the count's statement: %v", err)
	}
	statement := explaintest.Statement{SQL: sql, Args: args}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
		reads := 0.0
		var scans []string
		scoped := false
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation == "document_blocks" && node.Loops > 0 {
				reads += node.Loops
				scans = append(scans, fmt.Sprintf("%s (alias %s), %.0f loops", node, node.Alias, node.Loops))
			}
			if node.SubplanName == "CTE block_scope" {
				scoped = true
				if node.Loops > 0 {
					t.Errorf("under %s the count reads the whole read's block scope (%s, %.0f loops) where no block of the list moved", mode, node, node.Loops)
				}
			}
		}
		if !scoped {
			t.Errorf("under %s the count's plan holds no block_scope:\n%s", mode, explaintest.Outline(t, plan))
		}
		if reads == 0 || reads > probeIssueCiters {
			t.Errorf("under %s the count reads document_blocks %.0f times for %d blocks; want once each:\n  %s",
				mode, reads, probeIssueCiters, strings.Join(scans, "\n  "))
		}
	}
}

// Where the count reads its block scope (block_scope, referencedByBlockTest), it reads its edge
// rows once: the scope is of the rows the count counts, so no scan of block_refs or graph_tuples,
// the block-link read and its writer probes, runs under it, in the plan Postgres builds for the
// statement's values and in its generic plan. Over seedMovedDocument, counted for alice, who reads
// MOV, the moved document's blocks name its old ref_key, so the count's test of each reads the
// scope.
func TestTheCountReadsItsEdgeRowsOnceWhereItReadsTheBlockScope(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedMovedDocument(t, database.Pool)
	reader := referencedByReader{"alice, who reads MOV", model.Actor{Kind: "user", ID: "alice"},
		model.Viewer{Person: "alice", Open: true, Sees: []string{"MOV"}}}
	sql, args, err := referencedByCountStatement(reader.who, referencedByQueryFor("MOV-1", ReferencedByDetails, reader))
	if err != nil {
		t.Fatalf("write the count's statement: %v", err)
	}
	statement := explaintest.Statement{SQL: sql, Args: args}
	for _, mode := range explaintest.PlanCacheModes {
		t.Run(mode, func(t *testing.T) {
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
			nodes := explaintest.Nodes(t, plan)
			scope := slices.IndexFunc(nodes, func(node explaintest.Node) bool { return node.SubplanName == "CTE block_scope" })
			if scope < 0 || nodes[scope].Loops == 0 {
				t.Fatalf("the count's plan runs no block_scope, so the test judges none:\n%s", explaintest.Outline(t, plan))
			}
			var reread []string
			for _, at := range explaintest.Subtree(nodes, scope) {
				if node := nodes[at]; (node.Relation == "block_refs" || node.Relation == "graph_tuples") && node.Loops > 0 {
					reread = append(reread, fmt.Sprintf("%s (alias %s), %.0f loops", node, node.Alias, node.Loops))
				}
			}
			if len(reread) > 0 {
				t.Errorf("the count's block_scope reads the edge rows again:\n  %s", strings.Join(reread, "\n  "))
			}
		})
	}
}

// The count is sent as pgx's cached statement and planned generically, so each connection plans it
// once (ReferencedByCount): counted twice on one connection, its statement is a prepared statement
// of that connection whose two executions both ran its generic plan and neither a custom one. Sent
// unnamed with its values (pgx.QueryExecModeDescribeExec), it is no prepared statement of the
// connection; sent cached under plan_cache_mode auto, Postgres plans its first executions with
// their values.
func TestTheCountIsACachedGenericPlan(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByArmsFixture(t)
	ctx := context.Background()
	conn, err := fixture.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection: %v", err)
	}
	defer conn.Release()
	query := referencedByQueryFor(fixture.issue, ReferencedByDetails, referencedByBob)
	for range 2 {
		if _, err := ReferencedByCount(ctx, conn, referencedByBob.who, query); err != nil {
			t.Fatalf("count the list of %s: %v", fixture.issue, err)
		}
	}
	statement, _, err := referencedByCountStatement(referencedByBob.who, query)
	if err != nil {
		t.Fatalf("write the count's statement: %v", err)
	}
	var generic, custom int64
	err = conn.QueryRow(ctx, `select generic_plans, custom_plans from pg_prepared_statements where statement = $1`, statement).Scan(&generic, &custom)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the count's statement is no prepared statement of the connection it ran on twice")
	}
	if err != nil {
		t.Fatalf("read the connection's prepared statements: %v", err)
	}
	if generic != 2 || custom != 0 {
		t.Errorf("the count's two executions ran %d generic plans and %d custom ones; want 2 and 0", generic, custom)
	}
}

// The count reads in the caller's transaction it is passed (ReferencedByCount), the snapshot that
// holds the reader's grants: it answers what it answers on the pool, and leaves the transaction
// open, still holding a value the transaction set. Were it to begin and roll back a transaction of
// its own there, the rollback would end the caller's and the value.
func TestTheCountReadsInTheCallersTransaction(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByArmsFixture(t)
	ctx := context.Background()
	query := referencedByQueryFor(fixture.issue, ReferencedByDetails, referencedByBob)
	want, err := ReferencedByCount(ctx, fixture.database.Pool, referencedByBob.who, query)
	if err != nil {
		t.Fatalf("count the list of %s on the pool: %v", fixture.issue, err)
	}
	tx, err := fixture.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the caller's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const name = "the caller's transaction"
	if _, err := tx.Exec(ctx, `select set_config('application_name', $1, true)`, name); err != nil {
		t.Fatalf("set the transaction's own value: %v", err)
	}
	got, err := ReferencedByCount(ctx, tx, referencedByBob.who, query)
	if err != nil {
		t.Fatalf("count the list of %s in the caller's transaction: %v", fixture.issue, err)
	}
	if want == 0 || got != want {
		t.Errorf("the count in the caller's transaction is %d; on the pool %d, want the same and more than none", got, want)
	}
	var held string
	if err := tx.QueryRow(ctx, `select current_setting('application_name')`).Scan(&held); err != nil {
		t.Fatalf("read the transaction's own value: %v", err)
	}
	if held != name {
		t.Errorf("after the count the transaction's application_name is %q, want %q: the count ended the caller's transaction", held, name)
	}
}

// A count whose surface draws only a result, whose access rule reads no viewer as no list resolves
// it, answers the rows it holds, none on the arms' seed, for a reader the rule restricts: the
// statement binds the reader's access argument only where a test writes it, as Postgres refuses an
// argument no parameter of the statement reads.
func TestACountOfKindsWhoseRuleReadsNoViewerAnswers(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByArmsFixture(t)
	query := referencedByQueryFor(fixture.issue, ReferencedByHeader, referencedByBob)
	query.NodeKinds = drawnKinds(ReferencedByNodeKinds, []string{ResultNodeKind})
	count, err := ReferencedByCount(context.Background(), fixture.database.Pool, referencedByBob.who, query)
	if err != nil {
		t.Fatalf("count the list of %s drawing %s: %v", fixture.issue, ResultNodeKind, err)
	}
	if count != 0 {
		t.Errorf("the list of %s drawing %s holds %d rows; the seed writes none of that kind", fixture.issue, ResultNodeKind, count)
	}
}
