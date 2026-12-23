package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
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
	blockRefProbeBefore      = "20261126050007_graph_edges_store_class_last"
	blockRefProbeRestatement = "20261218043224_graph_edges_block_ref_probe_by_source"
	kindsRestatement         = "20261222162113_component_depends_kind"
	viewBefore               = "graph_edges_before"
)

const (
	probeIssueCiters    = 1700
	probeDocumentCiters = 3000
	probeOtherLinks     = 6
	probeOtherTargets   = 3500
)

const edgeRowsOpening = "select " + EdgesTag + " kind, other_kind, other_id, created_at, source_seq, at_block, dependency_kind from ("

func TestTheInboundEdgeReadProbesBlockRefsByEachTuplesSource(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	document := seedBlockRefProbe(t, ctx, database.Pool)
	createViewBefore(t, ctx, database.Pool)
	reader := model.Actor{Kind: "user", ID: "alice"}
	for _, node := range []struct {
		kind, id string
		citers   int
	}{
		{"issue", "PROBE-1", probeIssueCiters},
		{"artifact", document, probeDocumentCiters},
	} {
		recorder := &statementRecorder{Queryer: database.Pool}
		if _, err := Edges(ctx, recorder, reader, Query{Direction: "in", Kind: node.kind, ID: node.id}); err != nil {
			t.Fatalf("read the edges into %s %s: %v", node.kind, node.id, err)
		}
		if len(recorder.statements) == 0 || !strings.HasPrefix(recorder.statements[0].sql, edgeRowsOpening) {
			t.Fatalf("Edges sent %d statements into %s %s, and not readEdgeRows' first", len(recorder.statements), node.kind, node.id)
		}
		read := explaintest.Statement{SQL: recorder.statements[0].sql, Args: recorder.statements[0].args}
		control := explaintest.Statement{SQL: explaintest.Spliced(t, read.SQL, explaintest.Part{
			Name: "graph_edges as " + blockRefProbeBefore + " states it", Opens: "from graph_edges g ",
			Closes: "where g.to_kind", Text: "from " + viewBefore + " g ",
		}), Args: read.Args}

		answered, answeredBefore := statementRows(t, ctx, database.Pool, read), statementRows(t, ctx, database.Pool, control)
		if len(answered) != node.citers {
			t.Errorf("the read into %s %s answers %d rows; the fixture's %d blocks mention it once each", node.kind, node.id, len(answered), node.citers)
		}
		if !slices.Equal(answered, answeredBefore) {
			t.Errorf("the read into %s %s answers %d rows through graph_edges and %d through the view as %s states it",
				node.kind, node.id, len(answered), len(answeredBefore), blockRefProbeBefore)
		}

		var held float64
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from block_refs r
			where r.node_kind = 'block' and r.node_address in (
				select c.node_address from block_refs c where c.to_kind = $1 and c.to_id = $2 and c.node_kind = 'block')`,
			node.kind, node.id).Scan(&held); err != nil {
			t.Fatalf("count the block_refs rows of the blocks that mention %s %s: %v", node.kind, node.id, err)
		}
		if want := float64(node.citers * (1 + probeOtherLinks)); held != want {
			t.Fatalf("the blocks that mention %s %s hold %.0f block_refs rows; the fixture writes %.0f", node.kind, node.id, held, want)
		}
		check := func(tb testing.TB, mode string, plan json.RawMessage) {
			tb.Helper()
			var rows float64
			var reads, astray []string
			for _, scan := range explaintest.ScanReads(t, plan) {
				conds := strings.TrimSpace(scan.Node.IndexCond + " " + scan.Node.RecheckCond + " " + scan.Node.Filter)
				if scan.Relation != "block_refs" || !strings.Contains(conds, "edge.") || strings.Contains(conds, "artifact_id") {
					continue
				}
				rows += scan.RowsRead
				described := fmt.Sprintf("%s ran %.0f times, %.2f rows each, under `%s`", scan.Node, scan.Node.Loops, scan.Node.Rows, conds)
				reads = append(reads, described)
				if scan.Node.Type != "Bitmap Heap Scan" && scan.Node.Index != "block_refs_node_address" {
					astray = append(astray, "  "+described)
				}
			}
			t.Logf("under %s, the read into %s %s reads %.0f rows of block_refs for the tuple arm, against %.0f rows of the blocks that mention it:\n  %s",
				mode, node.kind, node.id, rows, held, strings.Join(reads, "\n  "))
			if len(reads) == 0 {
				tb.Errorf("under %s, the read into %s %s holds no read of block_refs keyed on the tuple arm's row, so the test judges none", mode, node.kind, node.id)
			}
			if len(astray) > 0 {
				tb.Errorf("under %s, the read into %s %s reads block_refs for the tuple arm other than through block_refs_node_address:\n%s",
					mode, node.kind, node.id, strings.Join(astray, "\n"))
			}
			if rows > 3*held {
				tb.Errorf("under %s, the read into %s %s reads %.0f rows of block_refs for the tuple arm, more than three times the %.0f rows of the %d blocks that mention it",
					mode, node.kind, node.id, rows, held, node.citers)
			}
		}
		for _, mode := range explaintest.PlanCacheModes {
			check(t, mode, explaintest.ExplainBuffered(t, ctx, database.Pool, read, mode, "json"))
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json")
			explaintest.RequireControlFails(t, "the read into "+node.kind+" "+node.id+" through the view as "+blockRefProbeBefore+" states it, under "+mode,
				"the control", "a probe by the tuple's source from one by its target", plan, func(tb testing.TB) { check(tb, mode, plan) })
		}
	}
	requireViewsAnswerAlike(t, ctx, database.Pool)
}

func seedBlockRefProbe(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	blocks := (probeIssueCiters + probeDocumentCiters) / 5
	seedInOneTransaction(t, ctx, pool, "probe fixture", []struct{ what, statement string }{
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
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			select artifact_id, block_id, node_id, to_kind, to_id, 'mentions', 1, 'block', node_id from probe_links`},
		{"mention each cited node from its citing documents", `
			insert into refs (from_kind, from_id, to_kind, to_id)
			select distinct 'artifact', artifact_id::text, to_kind, to_id from probe_links where to_id in ('PROBE-1', 'PROBE-2/cited')`},
	})
	if _, err := pool.Exec(ctx, `analyze graph_tuples, graph_nodes, block_refs, document_blocks, refs, artifacts`); err != nil {
		t.Fatalf("analyze the probe fixture: %v", err)
	}
	var document string
	if err := pool.QueryRow(ctx, `select ref_key from artifacts where issue_key = 'PROBE-2' and slug = 'cited'`).Scan(&document); err != nil {
		t.Fatalf("read the cited document's ref_key: %v", err)
	}
	return document
}

func createViewBefore(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, "create view "+viewBefore+" "+viewBeforeText(t)); err != nil {
		t.Fatalf("create graph_edges as %s states it: %v", blockRefProbeBefore, err)
	}
}

// graphEdgesStatement opens the view statement of a migration that restates graph_edges.
const graphEdgesStatement = "create or replace view graph_edges "

// viewText is the view statement of migration name, read from the embedded text of its up file,
// after graphEdgesStatement: its column list, its arms and its closing semicolon.
func viewText(t *testing.T, name string) string {
	t.Helper()
	text, err := fs.ReadFile(store.Migrations(), "migrations/"+name+".up.sql")
	if err != nil {
		t.Fatalf("read migration %s: %v", name, err)
	}
	_, view, found := strings.Cut(string(text), graphEdgesStatement)
	if !found {
		t.Fatalf("%s states no %q", name, graphEdgesStatement)
	}
	return view
}

// viewBeforeText is graph_edges as blockRefProbeBefore states it with the eighth column,
// dependency_kind, that kindsRestatement adds and refs' reads select: kindsRestatement's own view
// statement with its tuple arm's block_ref probe as blockRefProbeBefore states it. The probe is
// the run of lines in which blockRefProbeBefore's view and blockRefProbeRestatement's differ, and
// kindsRestatement, which restates blockRefProbeRestatement's view, holds that run once. Each
// view is read without its comment lines (statementLines), which a restatement may word anew.
func viewBeforeText(t *testing.T) string {
	t.Helper()
	before := statementLines(viewText(t, blockRefProbeBefore))
	after := statementLines(viewText(t, blockRefProbeRestatement))
	start := 0
	for start < len(before) && start < len(after) && before[start] == after[start] {
		start++
	}
	end := 0
	for end < len(before)-start && end < len(after)-start && before[len(before)-1-end] == after[len(after)-1-end] {
		end++
	}
	probeBefore := strings.Join(before[start:len(before)-end], "\n")
	probeAfter := strings.Join(after[start:len(after)-end], "\n")
	if probeAfter == "" {
		t.Fatalf("%s and %s state graph_edges alike, so neither has a probe of its own", blockRefProbeBefore, blockRefProbeRestatement)
	}
	kinds := strings.Join(statementLines(viewText(t, kindsRestatement)), "\n")
	if count := strings.Count(kinds, probeAfter); count != 1 {
		t.Fatalf("%s holds %s's block_ref probe %d times, not once:\n%s", kindsRestatement, blockRefProbeRestatement, count, probeAfter)
	}
	return strings.Replace(kinds, probeAfter, probeBefore, 1)
}

// statementLines is the lines of view, a view statement, except each line that holds a comment
// alone.
func statementLines(view string) []string {
	var lines []string
	for _, line := range strings.Split(view, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			lines = append(lines, line)
		}
	}
	return lines
}

func statementRows(t *testing.T, ctx context.Context, pool *store.Pool, statement explaintest.Statement) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `select answered::text from (`+statement.SQL+`) answered order by 1`, statement.Args...)
	if err != nil {
		t.Fatalf("run the statement: %v\n%s", err, statement.SQL)
	}
	answered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the statement's rows: %v", err)
	}
	return answered
}

func requireViewsAnswerAlike(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	rows := func(view string) []string {
		answered := statementRows(t, ctx, pool, explaintest.Statement{SQL: `select * from ` + view})
		if len(answered) == 0 {
			t.Fatalf("%s answers no row over the fixture", view)
		}
		return answered
	}
	migrated, before := rows("graph_edges"), rows(viewBefore)
	if !slices.Equal(migrated, before) {
		t.Errorf("graph_edges answers %d rows and the view as %s states it %d", len(migrated), blockRefProbeBefore, len(before))
	}
	t.Logf("graph_edges and the view as %s states it each answer the same %d rows", blockRefProbeBefore, len(migrated))
}
