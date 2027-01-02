package graphcensus

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const walkPlanBlocksPerDocument = 500

type walkPlanRead struct {
	name, table, index string
	statement          explaintest.Statement
}

func TestTheBackfillsWalksReadOnlyTheirBatch(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	seedWalkPlan(t, pool, 16)

	blocks, err := readBlockRows(ctx, database, "")
	if err != nil {
		t.Fatalf("read the first block batch: %v", err)
	}
	gotBlocks := make([]string, 0, len(blocks))
	for _, row := range blocks {
		gotBlocks = append(gotBlocks, row.address)
	}
	requireFirstBatch(t, "the block batch", gotBlocks, walkKeys(t, pool, `
		select node_id from document_blocks where node_kind is null order by node_id limit $1`))

	keys := explaintest.NewIndexKeys(pool)
	for _, walk := range []walkPlanRead{{
		name:      "the block batch",
		table:     "document_blocks",
		index:     "document_blocks_naming_no_node",
		statement: explaintest.Statement{SQL: BlockRowsStatement, Args: []any{"", backfillBatch, graphstore.NoEvent}},
	}} {
		t.Run(walk.index, func(t *testing.T) {
			ctx := testwait.Context(t)
			dropped := []explaintest.Statement{{SQL: "drop index " + walk.index}}
			for _, mode := range explaintest.PlanCacheModes {
				reads := relationReads(t, keys, explaintest.ExplainAfter(t, ctx, pool, nil, walk.statement, mode, "json"), walk.table, walk.index)
				switch {
				case len(reads.unprobed) > 0 || reads.probeLoops == 0:
					t.Errorf("%s under %s reads %s other than from its cursor through %s:\n  %s\nplan:\n%s", walk.name, mode, walk.table, walk.index,
						strings.Join(slices.Concat(reads.unprobed, reads.probed), "\n  "), explaintest.ExplainAfter(t, ctx, pool, nil, walk.statement, mode, "text"))
				case reads.rows > backfillBatch:
					t.Errorf("%s under %s reads %.0f rows of %s, want one batch, %d at most:\n  %s\nplan:\n%s", walk.name, mode, reads.rows, walk.table,
						backfillBatch, strings.Join(reads.probed, "\n  "), explaintest.ExplainAfter(t, ctx, pool, nil, walk.statement, mode, "text"))
				default:
					t.Logf("%s under %s reads %.0f rows of %s:\n  %s", walk.name, mode, reads.rows, walk.table, strings.Join(reads.probed, "\n  "))
				}

				control := relationReads(t, keys, explaintest.ExplainAfter(t, ctx, pool, dropped, walk.statement, mode, "json"), walk.table, walk.index)
				if len(control.unprobed) == 0 || control.rows <= backfillBatch {
					t.Errorf("%s with %s dropped, the control, reads %.0f rows of %s under %s, so the check cannot tell a read of every row from a batch:\n%s",
						walk.name, walk.index, control.rows, walk.table, mode, explaintest.ExplainAfter(t, ctx, pool, dropped, walk.statement, mode, "text"))
				} else {
					t.Logf("%s with %s dropped under %s reads %.0f rows of %s and fails the check, as the control must:\n  %s",
						walk.name, walk.index, mode, control.rows, walk.table, strings.Join(control.unprobed, "\n  "))
				}
			}
		})
	}
}

func TestTheWalkOfTheDocumentsReadsTheNodesOfItsStepAlone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	pool := database.Pool
	const documents, step = 3000, 1000
	seedWalkedIssues(t, database, 1, nil)
	seedWalkedDocuments(t, database, documents, nil, nil)
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze artifacts, graph_nodes`); err != nil {
		t.Fatalf("analyze the walked tables: %v", err)
	}
	read := objectKinds[slices.IndexFunc(objectKinds, func(kind objectKind) bool { return kind.kind == graphstore.KindArtifact })].read
	unbounded := strings.Replace(read, documentStepNodes, "", 1)
	if unbounded == read {
		t.Fatal("the control is the statement itself: the bounds of the nodes were not found in it")
	}
	keys := explaintest.NewIndexKeys(pool)
	byIndex, joinedWhole := "set local enable_seqscan = off", "set local enable_nestloop = off"
	nodesRead := func(sql string, settings ...string) (planReads, string) {
		plan := explaintest.AnalyzedPlanUnder(t, ctx, pool, sql, settings,
			fmt.Sprintf("WALK-10001/%d", 10000+documents-step), backfillBatch, fmt.Sprintf("WALK-10001/%d", 10000+documents))
		return relationReads(t, keys, plan, "graph_nodes", "graph_nodes_pkey"), explaintest.Outline(t, plan)
	}
	for _, settings := range [][]string{{byIndex}, {byIndex, joinedWhole}} {
		if reads, plan := nodesRead(read, settings...); reads.rows > step || len(reads.unprobed) > 0 {
			t.Errorf("under %q a step of %d documents reads %.0f nodes, and %q by no key, want those of its own documents by their key:\n%s", settings, step, reads.rows, reads.unprobed, plan)
		}
	}
	if reads, plan := nodesRead(unbounded, byIndex, joinedWhole); reads.rows < documents {
		t.Errorf("without its bounds, the control, a step of %d documents reads %.0f nodes, want all %d, so this test cannot tell the two apart:\n%s", step, reads.rows, documents, plan)
	}
}

const orphanedDocumentNodeAsJoins = `n.state <> 'gone'
		and not exists (select 1 from artifacts a where a.ref_key = n.id)
		and exists (select 1 from issues i where i.key = split_part(n.id, '/', 1))`

func TestAStepOfTheOrphanWalkProbesTheRowOfEachOfItsNodes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	pool := database.Pool
	const issues, documents, step, orphans = 1000, 3000, 1000, 2
	seedWalkedIssues(t, database, issues, []int{})
	seedWalkedDocuments(t, database, documents, nil, []int{documents - step + 1, documents})
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze artifacts, graph_nodes, issues`); err != nil {
		t.Fatalf("analyze the walked tables: %v", err)
	}
	asJoins := strings.Replace(orphanedDocumentStep, orphanedDocumentNode("n"), orphanedDocumentNodeAsJoins, 1)
	if asJoins == orphanedDocumentStep {
		t.Fatal("the control is the statement itself: its condition was not found in it")
	}
	keys := explaintest.NewIndexKeys(pool)
	byIndex, joinedWhole := "set local enable_seqscan = off", "set local enable_nestloop = off"
	stepRead := func(sql string, settings ...string) (rows, parents planReads, unprobed []string, plan string) {
		read := explaintest.AnalyzedPlanUnder(t, ctx, pool, sql, settings,
			fmt.Sprintf("WALK-10001/%d", 10000+documents-step), fmt.Sprintf("WALK-10001/%d", 10000+documents))
		nodes := relationReads(t, keys, read, "graph_nodes", "graph_nodes_pkey")
		rows, parents = relationReads(t, keys, read, "artifacts", "artifacts_ref_key_key"), relationReads(t, keys, read, "issues", "issues_pkey")
		return rows, parents, slices.Concat(nodes.unprobed, rows.unprobed, parents.unprobed), explaintest.Outline(t, read)
	}
	for _, settings := range [][]string{{byIndex}, {byIndex, joinedWhole}} {
		if rows, parents, unprobed, plan := stepRead(orphanedDocumentStep, settings...); rows.probeLoops != step || parents.probeLoops != orphans || len(unprobed) > 0 {
			t.Errorf("under %q a step of %d nodes, %d of them orphaned, probes artifacts %.0f times and issues %.0f times, and reads %q by no key, want the row of each node and the issue of each orphaned one:\n%s",
				settings, step, orphans, rows.probeLoops, parents.probeLoops, unprobed, plan)
		}
	}
	if rows, _, _, plan := stepRead(asJoins, byIndex, joinedWhole); rows.rows < documents-orphans {
		t.Errorf("as joins, the control, a step of %d nodes reads %.0f rows of artifacts, want all %d, so this test cannot tell the two apart:\n%s", step, rows.rows, documents-orphans, plan)
	}
}

func TestTheBackfillAnalyzesTheColumnsItsWalksReadBy(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedPreStoreDocument(t, database, "only")
	facts.LetRowsDiffer(t, database.Pool)
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body)
		select key, '{"kind":"user","id":"alice"}', 'A remark.' from issues where project_key = 'CORE'
	`); err != nil {
		t.Fatalf("write a comment naming no node: %v", err)
	}
	analyzed := func() int {
		var count int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_stats
			where schemaname = current_schema() and attname = 'node_kind'
			  and tablename in ('document_blocks', 'comments')
		`).Scan(&count); err != nil {
			t.Fatalf("read the statistics of node_kind: %v", err)
		}
		return count
	}
	if before := analyzed(); before != 0 {
		t.Fatalf("node_kind has statistics on %d of the two tables before the backfill, so this test cannot tell the backfill's analysis from another's", before)
	}
	if _, err := Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if after := analyzed(); after != 2 {
		t.Errorf("node_kind has statistics on %d of the two tables after the backfill, want 2", after)
	}
}

func seedWalkPlan(t *testing.T, pool *store.Pool, documents int) {
	t.Helper()
	ctx := context.Background()
	for _, step := range []struct {
		what, sql string
		args      []any
	}{
		{"seed project BWK", `insert into projects (key, name, default_assignee) values ('BWK', 'Backfill walks', 'alice')`, nil},
		{"seed the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'BWK-' || i, 'BWK', i, 'Issue ' || i, '{"kind":"user","id":"alice"}', 'U'
			from generate_series(1, $1::int) i`, []any{documents}},
		{"seed each issue's document", `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select key, 'BWK', 'spec', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}'
			from issues where project_key = 'BWK'`, nil},
		{"write the block rows naming no node", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select a.id, 'b' || k, a.ref_key || '#b' || k, 'paragraph', '', 'Block ' || k, 1, now()
			from artifacts a cross join generate_series(1, $1::int) k
			where a.project_key = 'BWK'`, []any{walkPlanBlocksPerDocument}},
	} {
		if _, err := pool.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze document_blocks, artifacts, issues`); err != nil {
		t.Fatalf("analyze the walked tables: %v", err)
	}
}

func walkKeys(t *testing.T, pool *store.Pool, query string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), query, backfillBatch)
	if err != nil {
		t.Fatalf("read the seeded keys: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the seeded keys: %v", err)
	}
	return keys
}

func requireFirstBatch(t *testing.T, batch string, got, want []string) {
	t.Helper()
	if len(want) != backfillBatch {
		t.Fatalf("the seed holds %d rows for %s, want at least %d", len(want), batch, backfillBatch)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s answered %d rows, want the first %d in the walk's order:\n got %q\nwant %q", batch, len(got), len(want), got, want)
	}
}
