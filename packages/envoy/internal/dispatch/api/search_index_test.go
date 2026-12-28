package api

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// A meaning transaction must override an inherited generic-plan policy even after a
// statement is cached, and release the connection with its original policy intact.
// If this test fails because it is brittle, delete it.
func TestMeaningScanKeepsCachedStatementsValueAware(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
	})
	deps.Store = database
	ctx := context.Background()
	parameters := searchParameters{text: "cached meaning", project: "CACHE", limit: 5, viewer: everyProjectViewer}
	arguments := presentMeaningArguments(t, ctx, database, parameters, queryVector(), (&fakeEmbedder{}).Identity())
	tx, err := directServer(deps).beginMeaningScan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const prepared = "meaning_value_aware_cache"
	if _, err := tx.Conn().Prepare(ctx, prepared, searchKinds(0).statements().meaningScoped); err != nil {
		t.Fatal(err)
	}
	vector := embed.Literal(queryVector())
	literals := make([]string, len(arguments))
	for index, argument := range arguments {
		literals[index] = searchSplitLiteral(t, argument, vector)
	}
	explain := "explain (analyze, format json) execute " + prepared + "(" +
		strings.Join(searchSplitValues(literals, vector), ", ") + ")"
	for execution := 1; execution <= 6; execution++ {
		var raw []byte
		if err := tx.QueryRow(ctx, explain).Scan(&raw); err != nil {
			t.Fatalf("execution %d: %v", execution, err)
		}
		explaintest.OnePlan(t, raw)
	}
	var generic, custom int64
	if err := tx.QueryRow(ctx,
		"select generic_plans, custom_plans from pg_prepared_statements where name = $1", prepared).Scan(&generic, &custom); err != nil {
		t.Fatal(err)
	}
	if generic != 0 || custom != 6 {
		t.Errorf("after execution 6: generic=%d custom=%d, want 0 generic and 6 value-aware plans", generic, custom)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var restored string
	if err := database.Pool.QueryRow(ctx, "select current_setting('plan_cache_mode')").Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if restored != "force_generic_plan" {
		t.Fatalf("pooled plan policy = %q, want its original force_generic_plan", restored)
	}
	keyword, err := directServer(deps).beginKeywordRead(ctx, searchParameters{limit: searchDefaultLimit, viewer: everyProjectViewer}, 15*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = keyword.Rollback(ctx) }()
	if err := keyword.QueryRow(ctx, "select current_setting('plan_cache_mode')").Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if restored != "force_generic_plan" {
		t.Fatalf("keyword plan policy = %q, want its unchanged force_generic_plan", restored)
	}
}

// The same prepared origin read takes its tree policy and cut from its arguments, with no
// transaction setup. Both search argument builders bind them after the credential and the
// caller's viewer, which q binds here as a search's own q does.
// If this test fails because it is brittle, delete it.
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
	for _, statement := range []string{"set local maintenance_work_mem = '1GB'", "set local max_parallel_maintenance_workers = 0", "set local statement_timeout = 0"} {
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

func withMeaningVectorsFilledAfter(t testing.TB, ctx context.Context, database *store.Store, write func()) {
	t.Helper()
	setEmbeddingsTriggers(t, ctx, database, "disable", "meaning_vectors_insert")
	write()
	setEmbeddingsTriggers(t, ctx, database, "enable", "meaning_vectors_insert")
	fillMeaningVectors(t, ctx, database)
}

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

func statementLiterals(t *testing.T, connection *pgxpool.Conn, statement string, arguments []any) (types, literals []string) {
	t.Helper()
	ctx := context.Background()
	types = statementTypes(t, connection, statement)
	if len(types) != len(arguments) {
		t.Fatalf("the statement takes %d parameters and %d arguments were given", len(types), len(arguments))
	}
	if len(types) == 0 {
		return types, nil
	}
	var query strings.Builder
	query.WriteString("select array[")
	for index, typeName := range types {
		if index > 0 {
			query.WriteByte(',')
		}
		fmt.Fprintf(&query, "quote_nullable(($%d::%s)::text)", index+1, typeName)
	}
	query.WriteByte(']')
	if err := connection.QueryRow(ctx, query.String(), arguments...).Scan(&literals); err != nil {
		t.Fatalf("quote the statement's parameters as %v: %v", types, err)
	}
	for index, name := range types {
		literals[index] += "::" + name
	}
	return types, literals
}

func statementTypes(t *testing.T, connection *pgxpool.Conn, statement string) []string {
	t.Helper()
	ctx := context.Background()
	description, err := connection.Conn().PgConn().Prepare(ctx, "", statement, nil)
	if err != nil {
		t.Fatalf("describe the statement's parameters: %v", err)
	}
	var types []string
	if err := connection.QueryRow(ctx, `
		select array(select format_type(oid, null)
		from unnest($1::oid[]) with ordinality as parameters(oid, n) order by n)`, description.ParamOIDs).Scan(&types); err != nil {
		t.Fatalf("name the statement's parameter types: %v", err)
	}
	return types
}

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

func (tree searchPlanTree) relationOf(t *testing.T, at int, catalog *planIndexCatalog) string {
	t.Helper()
	node := tree.nodes[at]
	if node.Relation == "" && node.Index != "" {
		table, _ := catalog.of(t, node.Index)
		return table
	}
	return node.Relation
}

func (tree searchPlanTree) underRelation(t *testing.T, at int, relation string, catalog *planIndexCatalog) bool {
	t.Helper()
	return tree.above(at, func(above int) bool { return tree.relationOf(t, above, catalog) == relation })
}

func (tree searchPlanTree) above(at int, holds func(above int) bool) bool {
	for above := tree.nodes[at].Parent; above >= 0; above = tree.nodes[above].Parent {
		if holds(above) {
			return true
		}
	}
	return false
}

func (tree searchPlanTree) physicalScanOf(t *testing.T, at int, relation string, catalog *planIndexCatalog) bool {
	t.Helper()
	return tree.relationOf(t, at, catalog) == relation &&
		(tree.nodes[at].Type != "Bitmap Index Scan" || !tree.underRelation(t, at, relation, catalog))
}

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

var embeddingsKind = regexp.MustCompile(`kind = '([a-z_]+)'`)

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

var searchIndexScanTypes = []string{"Index Scan", "Index Only Scan", "Bitmap Index Scan"}

var searchMeaningArmKinds = map[string]string{
	"issue": "issue", "document": "document_block", "comment": "comment_block", "ask": "ask_part", "message": "message_block",
}
