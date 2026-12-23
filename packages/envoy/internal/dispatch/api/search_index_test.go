package api

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The same prepared origin read takes its tree policy and cut from its arguments, with no
// transaction setup. Both search argument builders bind them after the credential and the
// caller's viewer, which q binds here as a search's own q does.
func TestSearchSnippetOriginsAreStatementArguments(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const text = "- [ ] <!-- -->"
	statement := `with q as (select $1::jsonb as viewer),
r as (select 'document'::text as kind, '00000000-0000-4000-8000-000000000001'::text as id),
txt as (select '` + text + `'::text as text),
src as (select txt.text from txt)
select origin.text, $3::timestamptz from q cross join r cross join txt cross join src
` + searchOriginLateral(0)
	cut := asof.CutAt(time.Unix(1700000000, 0))
	for _, atCut := range []bool{false, true} {
		ctx := t.Context()
		if atCut {
			ctx = asof.WithCut(ctx, cut)
		}
		for _, trees := range []bool{false, true} {
			parameters := searchParameters{trees: trees, viewer: everyProjectViewer}
			keyword := searchQueryArguments(ctx, parameters)
			meaning := searchMeaningQueryArguments(ctx, parameters, queryVector(), "origin-test")
			// Each from the viewer, the parameter after the credential, on.
			for _, arguments := range [][]any{keyword[searchSeenParam:], meaning[searchMeaningSeenParam:]} {
				var source *string
				var readCut *time.Time
				if err := database.Pool.QueryRow(t.Context(), statement, arguments...).Scan(&source, &readCut); err != nil {
					t.Fatalf("trees=%t, atCut=%t: %v", trees, atCut, err)
				}
				if trees && (source == nil || *source != text) || !trees && source != nil {
					t.Errorf("trees=%t: origin = %v, want the source only for trees", trees, source)
				}
				if atCut && (readCut == nil || !readCut.Equal(cut.Time())) || !atCut && readCut != nil {
					t.Errorf("atCut=%t: cut = %v, want the request's cut or null", atCut, readCut)
				}
			}
		}
	}
}

// withEmbeddingsGraphsBuiltAfter runs write with each HNSW index of embeddings dropped, then
// builds each again from the definition the catalog held for it. pgvector inserts a row into a
// live graph by searching the graph's pages for the row's neighbours, which is most of what
// writing a fixture of thousands of vectors costs; a build links the same rows in memory.
// maintenance_work_mem holds such a fixture's whole graph, and one process builds it: a parallel
// build keeps its graph in shared memory, of which the CI Postgres service has one gigabyte for
// every test beside this one.
func withEmbeddingsGraphsBuiltAfter(t *testing.T, ctx context.Context, database *store.Store, write func()) {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select c.relname, pg_get_indexdef(c.oid)
		  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam
		 where i.indrelid = 'embeddings'::regclass and a.amname = 'hnsw'
		 order by c.relname`)
	if err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var index [2]string
		return index, row.Scan(&index[0], &index[1])
	})
	if err != nil {
		t.Fatalf("read the HNSW indexes of embeddings: %v", err)
	}
	if len(indexes) == 0 {
		t.Fatal("embeddings has no HNSW index to build after the write")
	}
	for _, index := range indexes {
		if _, err := database.Pool.Exec(ctx, "drop index "+pgx.Identifier{index[0]}.Sanitize()); err != nil {
			t.Fatalf("drop %s: %v", index[0], err)
		}
	}
	write()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the build of the HNSW indexes: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{"set local maintenance_work_mem = '1GB'", "set local max_parallel_maintenance_workers = 0"} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, index := range indexes {
		if _, err := tx.Exec(ctx, index[1]); err != nil {
			t.Fatalf("build %s again: %v", index[0], err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the build of the HNSW indexes: %v", err)
	}
}

// withMeaningVectorsFilledAfter runs write with the per-row copy of each vector into
// meaning_vectors paused (migration 20261212052521's meaning_vectors_insert), then copies every
// vector of embeddings there by the boot's fill (fillMeaningVectors). For each row it copies, the
// trigger plans each statement of meaning_vectors_sync with that row's values
// (force_custom_plan), and for a fixture of thousands of vectors that costs more than the rest of
// the fixture together; the fill copies the same rows two hundred at a time, and leaves
// meaning_vectors as a deployment's stands once its fill is done. The pause covers inserted rows
// alone: a vector set by an update still runs its own trigger, and the fill copies it again to no
// change.
func withMeaningVectorsFilledAfter(t testing.TB, ctx context.Context, database *store.Store, write func()) {
	t.Helper()
	setEmbeddingsTriggers(t, ctx, database, "disable", "meaning_vectors_insert")
	write()
	setEmbeddingsTriggers(t, ctx, database, "enable", "meaning_vectors_insert")
	fillMeaningVectors(t, ctx, database)
}

// setEmbeddingsTriggers runs action, disable or enable, on each of triggers in one ALTER TABLE of
// embeddings, failing the test where a trigger is gone.
func setEmbeddingsTriggers(t testing.TB, ctx context.Context, database *store.Store, action string, triggers ...string) {
	t.Helper()
	actions := make([]string, len(triggers))
	for at, trigger := range triggers {
		actions[at] = action + " trigger " + trigger
	}
	if _, err := database.Pool.Exec(ctx, "alter table public.embeddings "+strings.Join(actions, ", ")); err != nil {
		t.Fatalf("%s the triggers %s of embeddings: %v", action, strings.Join(triggers, ", "), err)
	}
}

// fillMeaningVectors runs the fill of meaning_vectors (store.FillMeaningVectorsBatch, migration
// 20261212052520's meaning_vectors_fill_batch) over the whole of embeddings, as a deployment's
// boot runs it, from the first row and unpaused, and stops the test unless it then reads done.
// A database the migrations made with no vector records that fill done at once, so it is started
// again here; no other writer is on the database while it runs, so no batch yields to one.
func fillMeaningVectors(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill
		set kind = '', id = '', done = false, paused = false, requires_backup = false, backup_ref = null`); err != nil {
		t.Fatalf("start the fill of meaning_vectors from the first row of embeddings: %v", err)
	}
	for {
		batch, err := database.FillMeaningVectorsBatch(ctx)
		if err != nil {
			t.Fatalf("fill meaning_vectors: %v", err)
		}
		if batch.Done {
			return
		}
	}
}

// meaningVectorCopies reports whether relation, as a plan names it, holds copies of meaning_vectors:
// a project's partition, or the default partition, where the copies of a project with no partition
// of its own stand until the maintenance pass makes it one (store/README.md, "Meaning vectors").
func meaningVectorCopies(relation string) bool {
	return walkTwinPartition.MatchString(relation) || relation == "meaning_vectors_default" || relation == "meaning_vectors"
}

type planNode struct {
	NodeType    string     `json:"Node Type"`
	Alias       string     `json:"Alias,omitempty"`
	Relation    string     `json:"Relation Name,omitempty"`
	IndexName   string     `json:"Index Name,omitempty"`
	IndexCond   string     `json:"Index Cond,omitempty"`
	RecheckCond string     `json:"Recheck Cond,omitempty"`
	Filter      string     `json:"Filter,omitempty"`
	JoinFilter  string     `json:"Join Filter,omitempty"`
	JoinType    string     `json:"Join Type,omitempty"`
	SubplanName string     `json:"Subplan Name,omitempty"`
	Plans       []planNode `json:"Plans,omitempty"`
}

// statementLiterals is what explaintest.GenericPlan prepares statement under and executes it
// with: the type Postgres gives each of its parameters (statementTypes), and each of arguments
// written as a literal of that type, which Postgres writes itself (quote_nullable over the value
// cast to text), so no value is spelled by hand.
func statementLiterals(t *testing.T, connection *pgxpool.Conn, statement string, arguments []any) (types, literals []string) {
	t.Helper()
	ctx := context.Background()
	types = statementTypes(t, connection, statement)
	if len(types) != len(arguments) {
		t.Fatalf("the statement takes %d parameters and %d arguments were given", len(types), len(arguments))
	}
	for index, typeName := range types {
		var literal string
		if err := connection.QueryRow(ctx, "select quote_nullable(($1::"+typeName+")::text)", arguments[index]).Scan(&literal); err != nil {
			t.Fatalf("write $%d as a literal of %s: %v", index+1, typeName, err)
		}
		literals = append(literals, literal+"::"+typeName)
	}
	return types, literals
}

// statementTypes is the type Postgres gives each of statement's parameters, read from the
// server's own description of the statement as pgx reads it before it binds one.
func statementTypes(t *testing.T, connection *pgxpool.Conn, statement string) []string {
	t.Helper()
	ctx := context.Background()
	description, err := connection.Conn().PgConn().Prepare(ctx, "", statement, nil)
	if err != nil {
		t.Fatalf("describe the statement's parameters: %v", err)
	}
	types := make([]string, len(description.ParamOIDs))
	for index, oid := range description.ParamOIDs {
		if err := connection.QueryRow(ctx, "select format_type($1, null)", oid).Scan(&types[index]); err != nil {
			t.Fatalf("name the type of $%d: %v", index+1, err)
		}
	}
	return types
}

// planIndexCatalog answers, from the catalog, the table an index a plan names is on, the access
// method it is built with (hnsw, gin, btree) and the predicate of a partial index, each index read
// once: a Bitmap Index Scan names its index and no relation, what kind of read an index scan is
// depends on its index, and a scan of a partial index carries no condition its predicate implies.
type planIndexCatalog struct {
	database *store.Store
	read     map[string][3]string
}

func newPlanIndexCatalog(database *store.Store) *planIndexCatalog {
	return &planIndexCatalog{database: database, read: map[string][3]string{}}
}

func (c *planIndexCatalog) of(t *testing.T, index string) (table, method string) {
	t.Helper()
	known := c.index(t, index)
	return known[0], known[1]
}

// predicate is the predicate of a partial index, as pg_get_expr writes it, and empty for an index
// that holds every row of its table.
func (c *planIndexCatalog) predicate(t *testing.T, index string) string {
	t.Helper()
	return c.index(t, index)[2]
}

func (c *planIndexCatalog) index(t *testing.T, index string) [3]string {
	t.Helper()
	if known, ok := c.read[index]; ok {
		return known
	}
	var known [3]string
	if err := c.database.Pool.QueryRow(context.Background(), `
		select i.indrelid::regclass::text, am.amname::text, coalesce(pg_get_expr(i.indpred, i.indrelid), '')
		  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am am on am.oid = c.relam
		 where i.indexrelid = $1::regclass`, index).Scan(&known[0], &known[1], &known[2]); err != nil {
		t.Fatalf("read the table, access method and predicate of the index %s: %v", index, err)
	}
	c.read[index] = known
	return known
}

// searchPlanTree is a plan's nodes in the order explaintest.Nodes walks them, with each node's
// children (explaintest.Children), and the plan's JSON, which a failure outlines.
type searchPlanTree struct {
	nodes    []explaintest.Node
	children [][]int
	plan     json.RawMessage
}

func newSearchPlanTree(t testing.TB, plan json.RawMessage) searchPlanTree {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	return searchPlanTree{nodes: nodes, children: explaintest.Children(nodes), plan: plan}
}

// relationOf is the table the node at position at reads: the relation it names, or, for a
// Bitmap Index Scan, which names none, the table its index is on.
func (tree searchPlanTree) relationOf(t *testing.T, at int, catalog *planIndexCatalog) string {
	t.Helper()
	node := tree.nodes[at]
	if node.Relation == "" && node.Index != "" {
		table, _ := catalog.of(t, node.Index)
		return table
	}
	return node.Relation
}

// underRelation reports whether a node above at already accounts for a read of relation.
func (tree searchPlanTree) underRelation(t *testing.T, at int, relation string, catalog *planIndexCatalog) bool {
	t.Helper()
	return tree.above(at, func(above int) bool { return tree.relationOf(t, above, catalog) == relation })
}

// above reports whether holds is true of a node above at: its parent, or a parent of that node, up
// to the plan's root.
func (tree searchPlanTree) above(at int, holds func(above int) bool) bool {
	for above := tree.nodes[at].Parent; above >= 0; above = tree.nodes[above].Parent {
		if holds(above) {
			return true
		}
	}
	return false
}

// physicalScanOf counts a bitmap heap scan and its index children as one read. A correlated
// SubPlan below another scan is still a separate read, not part of that bitmap scan.
func (tree searchPlanTree) physicalScanOf(t *testing.T, at int, relation string, catalog *planIndexCatalog) bool {
	t.Helper()
	return tree.relationOf(t, at, catalog) == relation &&
		(tree.nodes[at].Type != "Bitmap Index Scan" || !tree.underRelation(t, at, relation, catalog))
}

// kindsArms is the arms of a meaning statement's kinds CTE: the children of the first Append
// under the plan named for the CTE that holds the kinds union, each the subtree of one select of
// its union, a keyword arm or a meaning arm, and false where the plan holds no such plan or
// Append. A weighted meaning statement reads kinds twice (ranked and totals), so Postgres plans it
// once as a CTE of its own, `CTE kinds`, which is how a plan without VERBOSE, naming no output,
// still tells the union's arms from the rest of it. A meaning statement of the present reads kinds
// once, through ranked, so Postgres plans both inline into the first CTE it reads more than once.
// That is `CTE ranked_legs` where the statement reads the own windows of the documents or
// comments its keyword arms keep, since legs and each kind's walk read ranked_legs; there `CTE
// legs` is the union of ranked_legs and the own-window reads, whose first Append holds no kinds
// arm. Elsewhere it is `CTE legs`, which the fused score and legs_unique both read
// (searchBM25MeaningPage, searchOwnWindowLegs).
func (tree searchPlanTree) kindsArms() ([]int, bool) {
	cte := -1
	for _, name := range []string{"CTE kinds", "CTE ranked_legs", "CTE legs"} {
		if cte = slices.IndexFunc(tree.nodes, func(node explaintest.Node) bool { return node.SubplanName == name }); cte >= 0 {
			break
		}
	}
	if cte < 0 {
		return nil, false
	}
	for queue := []int{cte}; len(queue) > 0; queue = queue[1:] {
		if tree.nodes[queue[0]].Type == "Append" {
			return tree.children[queue[0]], true
		}
		queue = append(queue, tree.children[queue[0]]...)
	}
	return nil, false
}

// embeddingsKind matches the window kind a scan of embeddings tests, as a plan writes it.
var embeddingsKind = regexp.MustCompile(`kind = '([a-z_]+)'`)

// meaningArms is every arm of the kinds CTE that reads embeddings or a partition of
// meaning_vectors, which only a meaning arm does, by the kind its scan tests (`issue`,
// `document_block`, ...), and false where the plan holds no kinds CTE. An arm of meaning_vectors
// reads its copies in CTEs it materializes (searchMeaningVectorArm's walk and exact read), so an
// arm's nodes are its subtree with the subtree of each CTE it scans. A scan of a partial index tests
// no condition the index's predicate implies, so the scan of a partial index on one kind, such as
// embeddings_cosine_issue, names its kind in that predicate alone, which is read from the catalog.
func (tree searchPlanTree) meaningArms(t *testing.T, catalog *planIndexCatalog) (map[string][]int, bool) {
	t.Helper()
	arms, found := tree.kindsArms()
	if !found {
		return nil, false
	}
	meaning := map[string][]int{}
	for _, arm := range arms {
		nodes := tree.throughCTEs(arm)
		for _, at := range nodes {
			relation := tree.relationOf(t, at, catalog)
			if relation != "embeddings" && relation != "meaning_vectors" && !walkTwinPartition.MatchString(relation) {
				continue
			}
			node := tree.nodes[at]
			tested := node.IndexCond + " " + node.RecheckCond + " " + node.Filter
			if node.Index != "" {
				tested += " " + catalog.predicate(t, node.Index)
			}
			if kind := embeddingsKind.FindStringSubmatch(tested); kind != nil {
				meaning[kind[1]] = nodes
				break
			}
		}
	}
	return meaning, true
}

// throughCTEs is the subtree of the node at root with the subtree of each CTE a node of it scans,
// and of each CTE those scan, each node once. A CTE defined inside a subtree it already holds is
// not followed by its name: the subtree holds it, and another arm can define a CTE of that name.
func (tree searchPlanTree) throughCTEs(root int) []int {
	var nodes []int
	held := map[int]bool{}
	for queue := []int{root}; len(queue) > 0; queue = queue[1:] {
		subtree := explaintest.Subtree(tree.nodes, queue[0])
		for _, at := range subtree {
			if !held[at] {
				held[at] = true
				nodes = append(nodes, at)
			}
		}
		for _, at := range subtree {
			name := tree.nodes[at].CTE
			if name == "" {
				continue
			}
			defined := func(node explaintest.Node) bool { return node.SubplanName == "CTE "+name }
			if slices.ContainsFunc(subtree, func(at int) bool { return defined(tree.nodes[at]) }) {
				continue
			}
			if cte := slices.IndexFunc(tree.nodes, defined); cte >= 0 && !held[cte] {
				queue = append(queue, cte)
			}
		}
	}
	return nodes
}

// searchIndexScanTypes is every plan node that reads a relation through an index and so can
// carry an "Index Cond", as explaintest.ScansWithoutIndexCond reads them.
var searchIndexScanTypes = []string{"Index Scan", "Index Only Scan", "Bitmap Index Scan"}

// searchMeaningArmKinds is the window kind the meaning arm of each of searchIndexedKinds tests on
// embeddings, which is how meaningArms keys the arm.
var searchMeaningArmKinds = map[string]string{
	"issue": "issue", "document": "document_block", "comment": "comment_block", "ask": "ask_part", "message": "message_block",
}
