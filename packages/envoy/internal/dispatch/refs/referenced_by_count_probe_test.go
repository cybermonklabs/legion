package refs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	probeIssueCiters    = 1700
	probeDocumentCiters = 3000
	probeOtherLinks     = 6
	probeOtherTargets   = 3500
)

func seedCitedNodes(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	blocks := (probeIssueCiters + probeDocumentCiters) / 5
	seedInOneTransaction(t, ctx, pool, "cited nodes", []struct{ what, statement string }{
		{"create the project", `insert into projects (key, name, default_assignee) values ('PROBE', 'PROBE', 'alice')`},
		{"create the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('PROBE-1', 'PROBE', 1, 'Cited', '{"kind":"user","id":"alice"}', 'U'),
			       ('PROBE-2', 'PROBE', 2, 'Citing', '{"kind":"user","id":"alice"}', 'U')`},
		{"create the documents", `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select 'PROBE-2', 'PROBE', 'doc-' || n, 'doc-' || n, 'doc', '{"kind":"user","id":"alice"}'::jsonb
			from generate_series(1, ` + strconv.Itoa(blocks) + `) n
			union all
			select 'PROBE-2', 'PROBE', 'cited', 'cited', 'doc', '{"kind":"user","id":"alice"}'::jsonb`},
		{"list the blocks", `
			create temporary table probe_blocks on commit drop as
			select a.id as artifact_id, 'b' || b as block_id, a.ref_key || '#b' || b as node_id,
			       (substr(a.slug, 5)::int - 1) * 5 + b as n
			from artifacts a cross join generate_series(1, 5) b
			where a.issue_key = 'PROBE-2' and a.slug like 'doc-%'`},
		{"list the links", `
			create temporary table probe_links on commit drop as
			select artifact_id, block_id, node_id,
			       case when n <= ` + strconv.Itoa(probeIssueCiters) + ` then 'issue' else 'artifact' end as to_kind,
			       case when n <= ` + strconv.Itoa(probeIssueCiters) + ` then 'PROBE-1' else 'PROBE-2/cited' end as to_id
			from probe_blocks
			union all
			select artifact_id, block_id, node_id, 'issue', 'OTHER-' || ((n * ` + strconv.Itoa(probeOtherLinks) + ` + k) % ` + strconv.Itoa(probeOtherTargets) + `)
			from probe_blocks cross join generate_series(1, ` + strconv.Itoa(probeOtherLinks) + `) k`},
		{"store the blocks' nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', node_id, 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0 from probe_blocks`},
		{"index the blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
			select artifact_id, block_id, node_id, 'paragraph', 'sha', 'excerpt', 1, now(), 'block', node_id from probe_blocks`},
		{"state each mention", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', node_id, 'mentions', to_kind, to_id, now(), '{"kind":"user","id":"alice"}', 0, true
			from probe_links order by node_id, to_kind, to_id`},
		{"carry each mention", `
			insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version)
			select 'artifact', artifact_id, block_id, 'mentions', to_kind, to_id, now(), 1 from probe_links`},
	})
	if _, err := pool.Exec(ctx, `analyze graph_tuples, graph_nodes, text_links, document_blocks, artifacts`); err != nil {
		t.Fatalf("analyze the cited nodes: %v", err)
	}
	var document string
	if err := pool.QueryRow(ctx, `select ref_key from artifacts where issue_key = 'PROBE-2' and slug = 'cited'`).Scan(&document); err != nil {
		t.Fatalf("read the cited document's ref_key: %v", err)
	}
	return document
}

// The candidates of a page (candidatesStatement) and the count (referencedByCountStatement) read the
// links into the issue in one read by an index, and no tuple that states a mention, over the cited
// nodes (seedCitedNodes), whose issue 1,700 blocks mention by a link and a tuple each, among 3,500
// other targets, in the plan Postgres builds for the statement's values and in its generic plan.
func TestReferencedByReadsTheLinksOnceAndNoTupleOfAMention(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedCitedNodes(t, ctx, database.Pool)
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
			links, tuples := 0.0, 0.0
			for _, node := range explaintest.Nodes(t, plan) {
				switch {
				case node.Loops == 0:
				case node.Relation == "text_links":
					links += node.Rows * node.Loops
					if node.Loops > 1 || node.Type == "Seq Scan" {
						t.Errorf("under %s %s reads text_links by a %s (alias %s) %.0f times:\n%s", mode, name, node, node.Alias, node.Loops, explaintest.Outline(t, plan))
					}
				case node.Relation == "graph_tuples":
					tuples += node.Loops * (node.Rows + node.RowsRemovedByFilter)
				}
			}
			if links != probeIssueCiters || tuples > 0 {
				t.Errorf("under %s %s reads %.0f links and %.0f tuples, want the issue's %d links and no tuple:\n%s", mode, name, links, tuples, probeIssueCiters, explaintest.Outline(t, plan))
			}
		}
	}
}

// The check of a batch reads the links of the texts it names: over the cited nodes, whose documents
// hold five citing blocks each, the scans of text_links in the check of a batch of 32 blocks answer no
// more rows than those documents hold.
func TestTheCheckReadsTheLinksOfTheTextsItNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedCitedNodes(t, ctx, database.Pool)
	who := model.Actor{Kind: "user", ID: "alice", Viewer: &model.Viewer{Person: "alice", Open: true, Sees: []string{"PROBE"}}}
	candidates, err := readReferencedByCandidates(ctx, database.Pool, candidatesStatement(), "PROBE-1")
	if err != nil {
		t.Fatalf("read the candidates: %v", err)
	}
	batch := candidates[:referencedByFirstChecks]
	texts := map[string]bool{}
	for _, candidate := range batch {
		texts[candidate.text] = true
	}
	argument, err := readerAccess(who)
	if err != nil {
		t.Fatalf("read the reader's access: %v", err)
	}
	sql, args, err := edgeRowsStatement(who, argument, Query{Direction: "in", Kind: "issue", ID: "PROBE-1", list: checkRead(batch)})
	if err != nil {
		t.Fatalf("write the check's statement: %v", err)
	}
	statement := explaintest.Statement{SQL: sql + edgeRowsOrder, Args: args}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
		links := 0.0
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation == "text_links" {
				links += node.Loops * (node.Rows + node.RowsRemovedByFilter)
			}
		}
		if links < referencedByFirstChecks || links > float64(5*len(texts)) {
			t.Errorf("under %s the check reads %.0f links for %d blocks of %d texts; want each block's, and no more than the texts hold:\n%s",
				mode, links, len(batch), len(texts), explaintest.Outline(t, plan))
		}
	}
}

// The count reads each counted block's row of document_blocks once, for the test that its loader
// answers a node (referencedByBlockTest): over the cited nodes (seedCitedNodes), counted for
// alice, who reads PROBE, whose access rule holds each source, the plan's reads of document_blocks
// run at most once for each of the 1,700 blocks that mention PROBE-1, in the plan Postgres builds
// for the statement's values and in its generic plan.
func TestTheCountReadsEachBlocksRowOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedCitedNodes(t, ctx, database.Pool)
	reader := referencedByReader{"alice, who reads PROBE", model.Actor{Kind: "user", ID: "alice"},
		model.Viewer{Person: "alice", Open: true, Sees: []string{"PROBE"}}}
	query := referencedByQueryFor("PROBE-1", ReferencedByDetails, reader)
	sql, args, err := referencedByCountStatement(query.reading(reader.who), query)
	if err != nil {
		t.Fatalf("write the count's statement: %v", err)
	}
	statement := explaintest.Statement{SQL: sql, Args: args}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
		reads := 0.0
		var scans []string
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation == "document_blocks" && node.Loops > 0 {
				reads += node.Loops
				scans = append(scans, fmt.Sprintf("%s (alias %s), %.0f loops", node, node.Alias, node.Loops))
			}
		}
		if reads == 0 || reads > probeIssueCiters {
			t.Errorf("under %s the count reads document_blocks %.0f times for %d blocks; want once each:\n  %s",
				mode, reads, probeIssueCiters, strings.Join(scans, "\n  "))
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
