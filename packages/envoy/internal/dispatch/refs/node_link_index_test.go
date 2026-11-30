package refs

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// nodeLinkIssueLinks is how many blocks link the issue of the node-link case, each a block's
// mention the store holds as a tuple, whose block_refs row names the block's node. It is the
// plan's 300, at which the case held across -count=20.
const nodeLinkIssueLinks = 300

// nodeLinkOutsideBlocks is how many more blocks the case's documents hold, none of which links the
// issue, so block_refs is read by the planner at a size where an index of it is worth reading.
const nodeLinkOutsideBlocks = 3000

// nodeLinkBlockLinks is how many links each block holds, the issue's among them on a block that
// links it, the others each to one of a hundred other issues: as on production, a block's node
// names a few rows of block_refs, so a read of block_refs by the node alone reads rows the
// view's probe then throws away.
const nodeLinkBlockLinks = 4

// nodeLinkPlanSettings is what each plan of the case is read under: the planner's own settings,
// with JIT off as on production's database.
var nodeLinkPlanSettings = []string{"set local jit = off"}

// graph_edges' tuple arm keeps a block's link only while the block_refs row of the pair carries
// the block's node (migration 20261109215947), and probes block_refs for it as a subplan with five
// equalities, node_kind, node_address, kind, to_kind and to_id, each bound from the tuple.
// Through block_refs_to_source, which keys every block link into the issue, and
// block_refs_node_address, which keys none of the link's columns, production read that probe as a
// BitmapAnd of both and read every block link into the issue once for each of them.
// block_refs_node_link (20261130175202) keys all five, so the probe reads the one row it asks for.
//
// On an issue that nodeLinkIssueLinks blocks link, analyzed, the plan of readEdgeRows' in read of
// the issue reads each probe of block_refs (alias projected) as an index scan of
// block_refs_node_link whose Index Cond names all five columns, and builds no BitmapAnd over
// block_refs_to_source: the plan Postgres builds for the statement's values, run, and the generic
// plan, which a connection keeps for the statement once it has run it five times.
//
// The count's tuple arm makes the same test (blockRefCarries), but as a semi-join whose inner
// side Postgres keys on the block's node alone, the link's kind joined as a filter: under both
// plans it reads the node's few rows through block_refs_node_address, the narrower index whose
// key is the node, and chooses that over block_refs_node_link at 4, 8, 16 and 32 links a block.
// That read keys none of the issue's other block links, so BacklinkCounts' statement is held to
// reading its probe through an index keyed on the node, either of the two, with no BitmapAnd over
// block_refs_to_source.
func TestTheTupleArmReadsItsBlockRefsRowThroughTheNodeLinkIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const issue = "CORE-1"
	writeNodeLinkSeed(t, database.Pool, issue)

	recorder := &statementRecorder{Queryer: database.Pool}
	if _, err := readEdgeRows(ctx, recorder, model.Actor{}, Query{Direction: "in", Kind: "issue", ID: issue}); err != nil {
		t.Fatalf("read the edges into %s: %v", issue, err)
	}
	if len(recorder.statements) != 1 {
		t.Fatalf("readEdgeRows sent %d statements; the case reads its one", len(recorder.statements))
	}
	edges := recorder.statements[0]
	count, countArgs, err := backlinkCountStatement(model.Actor{}, "issue", []string{issue}, nil)
	if err != nil {
		t.Fatalf("build the count of %s: %v", issue, err)
	}

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	quoted := `'` + issue + `'::text`
	for _, read := range []struct {
		name, prepared, statement string
		args                      []any
		types, literals           []string
		probe                     nodeLinkProbe
	}{
		{name: "readEdgeRows' in read of the issue", prepared: "node_link_edges", statement: edges.sql, args: edges.args,
			types: []string{"text", "jsonb"}, literals: []string{quoted, "null"},
			probe: nodeLinkProbe{indexes: []string{"block_refs_node_link"}, keyed: []string{"node_kind", "node_address", "kind", "to_kind", "to_id"}}},
		{name: "BacklinkCounts' count of the issue", prepared: "node_link_count", statement: count, args: countArgs,
			types: []string{"text", "text[]", "jsonb"}, literals: []string{quoted, textArrayLiteral(nodeKinds), "null"},
			probe: nodeLinkProbe{indexes: []string{"block_refs_node_link", "block_refs_node_address"}, keyed: []string{"node_kind", "node_address"}}},
	} {
		custom := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, read.statement, nodeLinkPlanSettings, read.args...)
		read.probe.require(t, custom, read.name+" under its custom plan", true)
		generic := explaintest.GenericPlan(t, ctx, connection, read.prepared, read.statement, read.types, read.literals, nodeLinkPlanSettings...)
		read.probe.require(t, generic, read.name+" under its generic plan", false)
	}
}

// nodeLinkProbe is how a statement's plan must read block_refs as the tuple arm's probe: through
// one of indexes, with an Index Cond that names each of keyed.
type nodeLinkProbe struct {
	indexes, keyed []string
}

// require holds plan's reads of block_refs as the tuple arm's probe (alias projected, which the
// planner numbers where the statement names it more than once, as the view does) to the probe:
// each is an index scan of one of its indexes whose Index Cond names each of its keyed columns, at
// least one of them is in the plan, each ran where the plan was run (ran), and no BitmapAnd of the
// plan reads block_refs_to_source.
func (p nodeLinkProbe) require(t *testing.T, plan json.RawMessage, subject string, ran bool) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	probes := 0
	for _, node := range nodes {
		if node.Relation != "block_refs" || !projectedAlias.MatchString(node.Alias) {
			continue
		}
		probes++
		keyed := node.Type == "Index Scan" || node.Type == "Index Only Scan"
		for _, column := range p.keyed {
			keyed = keyed && regexp.MustCompile(`\(`+column+` = `).MatchString(node.IndexCond)
		}
		if !keyed || !slices.Contains(p.indexes, node.Index) {
			t.Errorf("%s reads the tuple arm's block_refs row by %s (Index Cond %s, Filter %s); want an index scan of one of %v keyed on %v:\n%s",
				subject, node, node.IndexCond, node.Filter, p.indexes, p.keyed, explaintest.Outline(t, plan))
		}
		if ran && node.Loops == 0 {
			t.Errorf("%s never ran its probe %s, so the plan says nothing of it:\n%s", subject, node, explaintest.Outline(t, plan))
		}
	}
	if probes == 0 {
		t.Errorf("%s reads block_refs as the tuple arm's probe nowhere:\n%s", subject, explaintest.Outline(t, plan))
	}
	for at, node := range nodes {
		if node.Type != "BitmapAnd" {
			continue
		}
		for _, member := range explaintest.Subtree(nodes, at) {
			if nodes[member].Index == "block_refs_to_source" {
				t.Errorf("%s builds a BitmapAnd over block_refs_to_source:\n%s", subject, explaintest.Outline(t, plan))
			}
		}
	}
}

// projectedAlias is the name a plan gives the probe's block_refs, `projected` or the planner's
// numbered form of it.
var projectedAlias = regexp.MustCompile(`^projected(_[0-9]+)?$`)

// writeNodeLinkSeed writes issue and nodeLinkIssueLinks blocks that link it, ten to a document,
// and nodeLinkOutsideBlocks more blocks that do not, each block holding nodeLinkBlockLinks links,
// as the block index writes a link whose block names its node: the block's node, its
// document_blocks row and its block_refs rows naming that node, and each mention as the store's
// tuple. It commits and analyzes every table the two statements read.
func writeNodeLinkSeed(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	ctx := context.Background()
	const perDocument = 10
	documents := (nodeLinkIssueLinks + nodeLinkOutsideBlocks) / perDocument
	subjectDocuments := nodeLinkIssueLinks / perDocument
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, step := range []struct {
		what, statement string
		args            []any
	}{
		{"create the project", `insert into projects (key, name, default_assignee) values ('CORE', 'CORE project', 'alice')`, nil},
		{"create the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'CORE-' || n, 'CORE', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U'
			from generate_series(1, 101) n`, nil},
		{"create the documents", `
			insert into artifacts (project_key, slug, name, kind, created_by)
			select 'CORE', 'doc-' || n, 'doc-' || n, 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(1, $1::int) n`, []any{documents}},
		{"write the blocks' nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', a.ref_key || '#b' || b, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
			from artifacts a cross join generate_series(1, $1::int) b where a.project_key = 'CORE'`, []any{perDocument}},
		{"index the blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
			select a.id, 'b' || b, a.ref_key || '#b' || b, 'paragraph', 'sha', 'excerpt', 1, now(), 'block', a.ref_key || '#b' || b
			from artifacts a cross join generate_series(1, $1::int) b where a.project_key = 'CORE'`, []any{perDocument}},
		// Link k of block b of document n: the issue for the first link of each block of a
		// subject document, else one of CORE-2 to CORE-101, a different one for each k.
		{"write the block links", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			select a.id, 'b' || b, a.ref_key || '#b' || b, 'issue',
			       case when k = 0 and substr(a.slug, 5)::int <= $2::int then $3
			            else 'CORE-' || (2 + ((substr(a.slug, 5)::int * $1::int + b) * $4::int + k) % 100) end,
			       'mentions', 1, 'block', a.ref_key || '#b' || b
			from artifacts a cross join generate_series(1, $1::int) b cross join generate_series(0, $4::int - 1) k
			where a.project_key = 'CORE'`, []any{perDocument, subjectDocuments, issue, nodeLinkBlockLinks}},
		{"state the block links as tuples", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'block', r.node_address, r.kind, r.to_kind, r.to_id, now(), '{"kind":"user","id":"alice"}', 0
			from block_refs r`, nil},
	} {
		if _, err := tx.Exec(ctx, step.statement, step.args...); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	if _, err := pool.Exec(ctx, "analyze projects, issues, artifacts, graph_nodes, document_blocks, block_refs, graph_tuples"); err != nil {
		t.Fatalf("analyze the seed: %v", err)
	}
	var links int
	if err := pool.QueryRow(ctx, `select count(*) from graph_edges where to_kind = 'issue' and to_id = $1`, issue).Scan(&links); err != nil {
		t.Fatalf("count the links into %s: %v", issue, err)
	}
	if links != nodeLinkIssueLinks {
		t.Fatalf("the view answers %d links into %s; the seed wrote %d", links, issue, nodeLinkIssueLinks)
	}
}
