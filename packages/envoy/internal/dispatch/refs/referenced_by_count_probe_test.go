package refs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The candidates of a page (candidatesStatement) and the count (referencedByCountStatement) read the
// tuples into the issue through the index that holds them in the order of their relations, and sort
// none before they pick the newest tuple of each relation; and each of their reads of block_refs is
// one read by an index, not one for each tuple. Both are judged over the probe fixture
// (seedBlockRefProbe), whose issue 1,700 blocks mention by a tuple each, among 3,500 other targets,
// in the plan Postgres builds for the statement's values and in its generic plan. Every page of the
// tuples is visible first, since the planner prices an index that holds all it reads by that. One
// vacuum is not enough for it: the server commits asynchronously, and a vacuum does not mark a page
// whose rows' commit is not flushed yet.
func TestReferencedByReadsTheTuplesInOrderAndEachLinkTableOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBlockRefProbe(t, ctx, database.Pool)
	testwait.Until(t, "every page of graph_tuples all-visible", func() (string, bool) {
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum (analyze) graph_tuples`); err != nil {
			t.Fatalf("vacuum graph_tuples: %v", err)
		}
		var pages, visible int
		if err := database.Pool.QueryRow(ctx, `select relpages, relallvisible from pg_class where oid = 'graph_tuples'::regclass`).Scan(&pages, &visible); err != nil {
			t.Fatalf("read the visibility of graph_tuples: %v", err)
		}
		return fmt.Sprintf("%d of %d pages all-visible", visible, pages), pages > 0 && visible == pages
	})
	reader := referencedByReader{"alice, who reads PROBE", model.Actor{Kind: "user", ID: "alice"},
		model.Viewer{Person: "alice", Open: true, Sees: []string{"PROBE"}}}
	query := referencedByQueryFor("PROBE-1", ReferencedByDetails, reader)
	count, args, err := referencedByCountStatement(query.reading(reader.who), query)
	if err != nil {
		t.Fatalf("write the count's statement: %v", err)
	}
	for name, statement := range map[string]explaintest.Statement{
		"the candidates": {SQL: candidatesStatement(), Args: []any{"PROBE-1"}},
		"the count":      {SQL: count, Args: args},
	} {
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
			nodes := explaintest.Nodes(t, plan)
			tuples := 0
			for _, node := range nodes {
				if node.Loops == 0 {
					continue
				}
				if node.Relation == "block_refs" && (node.Loops > 1 || node.Type == "Seq Scan") {
					t.Errorf("under %s %s reads block_refs by a %s (alias %s) %.0f times:\n%s", mode, name, node, node.Alias, node.Loops, explaintest.Outline(t, plan))
				}
				if node.Relation != "graph_tuples" {
					continue
				}
				tuples++
				if node.Index != "graph_tuples_current_in" || nodes[node.Parent].Type != "Unique" {
					t.Errorf("under %s %s reads the tuples through %s, not in order through graph_tuples_current_in, a partial index that serves only a read whose own text proves its predicate (edgeTuple):\n%s", mode, name, node, explaintest.Outline(t, plan))
				}
			}
			if tuples != 1 {
				t.Errorf("under %s %s reads graph_tuples in %d places, want one:\n%s", mode, name, tuples, explaintest.Outline(t, plan))
			}
		}
	}
}

// The count reads each counted block's row of document_blocks once, and the document that holds its
// blocks once, whatever their number: over the probe fixture (seedBlockRefProbe), counted for alice,
// who reads PROBE, whose access rule holds each source, while no project is private and while one
// is, the 1,700 blocks that mention PROBE-1 are counted, five to a document, in the plan Postgres
// builds for the statement's values and in its generic plan. One read more finds the documents
// attached to the issue.
func TestTheCountReadsEachBlocksRowAndEachDocumentOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedBlockRefProbe(t, ctx, database.Pool)
	for _, anyPrivate := range []bool{false, true} {
		reader := referencedByReader{fmt.Sprintf("alice, who reads PROBE (some project is private: %t)", anyPrivate), model.Actor{Kind: "user", ID: "alice"},
			model.Viewer{Person: "alice", Open: true, AnyPrivate: anyPrivate, Sees: []string{"PROBE"}}}
		query := referencedByQueryFor("PROBE-1", ReferencedByDetails, reader)
		sql, args, err := referencedByCountStatement(query.reading(reader.who), query)
		if err != nil {
			t.Fatalf("write the count's statement: %v", err)
		}
		statement := explaintest.Statement{SQL: sql, Args: args}
		if count, err := ReferencedByCount(ctx, database.Pool, reader.who, query); err != nil || count != probeIssueCiters {
			t.Errorf("for %s the count is %d (%v), want the %d blocks that mention PROBE-1", reader.name, count, err, probeIssueCiters)
		}
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
			reads, scans := map[string]float64{}, map[string][]string{}
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Loops == 0 {
					continue
				}
				if node.Relation == "document_blocks" && node.Type == "Seq Scan" {
					t.Errorf("for %s under %s the count reads document_blocks whole", reader.name, mode)
				}
				reads[node.Relation] += node.Loops
				scans[node.Relation] = append(scans[node.Relation], fmt.Sprintf("%s (alias %s), %.0f loops", node, node.Alias, node.Loops))
			}
			for relation, most := range map[string]float64{"document_blocks": probeIssueCiters, "artifacts": probeIssueCiters/5 + 1} {
				if reads[relation] == 0 || reads[relation] > most {
					t.Errorf("for %s under %s the count reads %s %.0f times, want at most %.0f:\n  %s",
						reader.name, mode, relation, reads[relation], most, strings.Join(scans[relation], "\n  "))
				}
			}
		}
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
	statement, _, err := referencedByCountStatement(query.reading(referencedByBob.who), query)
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
