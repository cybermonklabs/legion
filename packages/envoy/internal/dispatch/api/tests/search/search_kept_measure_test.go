//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type keptMeasured struct {
	arm   *core.MeaningVectorArmKindForTest
	graph store.MeaningGraphKind
	name  string
	rows  int
	from  int
	most  int
	sizes []int
}

type keptMeasure struct {
	database *store.Store
	server   *core.Server
	vector   []float32
	issues   int
}

func TestMeasureKeptItemsSmall(t *testing.T) { measureKeptItems(t, "small", 2079, 4290, 10600) }
func TestMeasureKeptItemsOne(t *testing.T)   { measureKeptItems(t, "1x", 10396, 21454, 53000) }
func TestMeasureKeptItemsTen(t *testing.T)   { measureKeptItems(t, "10x", 103960, 214537, 525642) }

func fillExec(t *testing.T, conn *pgxpool.Conn, what, sql string, arguments ...any) {
	t.Helper()
	started := time.Now()
	if _, err := conn.Exec(t.Context(), sql, arguments...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	t.Logf("fill: %s in %v", what, time.Since(started).Round(time.Millisecond))
}

const measuredBase = `timestamptz '2025-01-01 00:00:00+00'`

func measureKeptItems(t *testing.T, scale string, issues, asks, messages int) {
	ctx := t.Context()
	database := storetest.Open(t)
	options := testserver.TestServerOptions{Store: database, Embedder: filteredEmbedder{}, MeaningVectorArms: true}
	options.SearchItemsWorkerRuns = false
	handler, deps, served, stop := testserver.NewStoppableTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, "MEAS", "Measured template "+filteredMarker(1, 500), "").Key
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Measured question " + filteredMarker(2, 500) + "?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", response.Code, response.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, response).ID
	message := apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": "Measured message " + filteredMarker(3, 500) + "."}, "alice").ID
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, deps)
	apitest.ProcessAllPending(t, database, filteredEmbedder{})
	apitest.DrainSearchItems(t, ctx, database)
	stop()
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the partitions: %v", err)
	}

	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	fillExec(t, conn, "settings", `set session_replication_role = replica; set synchronous_commit = off; set jit = off; set statement_timeout = 0; set work_mem = '256MB'`)
	fillExec(t, conn, "drop the indexes no measured statement reads", `do $$ declare r record; begin
		for r in select indexname from pg_indexes where schemaname = 'public'
		   and (tablename = 'embeddings' and indexdef ~* 'using hnsw' or tablename in ('issues', 'asks', 'messages') and indexdef ~* 'using gin'
		     or tablename = 'search_items' and indexdef ~* 'using (gin|bm25)')
		loop execute format('drop index public.%I', r.indexname); end loop; end $$`)
	fillExec(t, conn, "the templates' times", `update issues set created_at = `+measuredBase+`, updated_at = `+measuredBase+`; update issue_list_times set updated_at = `+measuredBase+`;
		update asks set created_at = `+measuredBase+`; update messages set created_at = `+measuredBase+`; update search_items set written_at = `+measuredBase+`; select setseed(0.25)`)
	fillExec(t, conn, "text pool", `create table measured_text as select g as k, x.txt, to_tsvector('simple', x.txt) as ts
		from generate_series(0, 499) g cross join lateral (select string_agg('word' || (1 + floor(random() * 20000))::int, ' ') as txt
			from generate_series(1, 40 + (g * 37) % 160)) x`)
	fillExec(t, conn, "vector pool", `create table measured_pool as select p, g as k, x.v from generate_series(1, 3) p cross join generate_series(0, 999) g
		cross join lateral (select array_agg((random() - 0.5)::real)::vector(1536) as v from generate_series(1, 1536) where g * p >= 0) x;
		create index on measured_pool (p, k); analyze measured_pool; analyze measured_text`)

	kinds := []*keptMeasured{
		{arm: core.MeaningVectorIssueArmForTest, name: "issue", rows: issues, from: 0},
		{arm: core.MeaningVectorAskArmForTest, name: "ask", rows: asks, from: 120000},
		{arm: core.MeaningVectorMessageArmForTest, name: "message", rows: messages, from: 350000},
	}
	for _, kind := range kinds {
		kind.graph = core.MeaningVectorArmKindGraphForTest(kind.arm)
		kind.most = int(core.MeaningWalkBreakEvenVectorsForTest(kind.graph.OneProjectDepth, int64(kind.rows)))
		left := kind.rows * 9 / 10
		for _, size := range []int{kind.most / 2, kind.most, kind.most * 3 / 2} {
			if size <= left && !slices.Contains(kind.sizes, size) {
				kind.sizes, left = append(kind.sizes, size), left-size
			}
		}
		t.Logf("%s %s: %d rows, one-project depth %d, bound %d, filter sizes %v", scale, kind.name, kind.rows, kind.graph.OneProjectDepth, kind.most, kind.sizes)
	}
	groups := func(prefix, rank string, kind *keptMeasured, other string) string {
		sql, below := "case", 0
		for _, size := range kind.sizes {
			below += size
			sql += fmt.Sprintf(" when %s < %d then '%s%d'", rank, below, prefix, size)
		}
		return sql + " else " + other + " end"
	}
	rank := func(prime, rows int) string { return fmt.Sprintf("((n::bigint * %d) %% %d)", prime, rows) }
	author := func(kind *keptMeasured) string {
		return "jsonb_build_object('kind', 'user', 'id', " + groups("a", rank(7919, kind.rows), kind, "'other-' || (n % 40)") + ")"
	}
	stamp := func(seconds string) string { return "(" + measuredBase + " + " + seconds + " * interval '1 second')" }

	fillExec(t, conn, "issues", fmt.Sprintf(`insert into issues select r.* from generate_series(2, %d) n
		join measured_text x on x.k = n %% 500 join issues t on t.key = $1
		cross join lateral jsonb_populate_record(t, jsonb_build_object('key', 'MEAS-' || n, 'number', n, 'title', left(x.txt, 80), 'search', x.ts::text,
			'status', %s, 'created_by', %s, 'created_at', %s, 'updated_at', %s, 'rank', lpad(n::text, 9, '0'))) r`,
		issues, groups("s", rank(104729, issues), kinds[0], "(array['triage','backlog','done','todo'])[1 + n % 4]"), author(kinds[0]), stamp("n"), stamp(rank(15485863, issues))), issue)
	fillExec(t, conn, "another project's issues", fmt.Sprintf(`insert into issues select r.* from generate_series(1, %d) n
		join measured_text x on x.k = n %% 500 join issues t on t.key = $1
		cross join lateral jsonb_populate_record(t, jsonb_build_object('key', 'OTHA-' || n, 'number', n, 'project_key', 'OTHA', 'title', left(x.txt, 80), 'search', x.ts::text,
			'created_at', %s, 'updated_at', %s, 'rank', lpad(n::text, 9, '0'))) r`, 3*issues, stamp("n"), stamp(rank(15485863, 3*issues))), issue)
	fillExec(t, conn, "issue_list_times", `insert into issue_list_times (key, updated_at, closed_at) select key, updated_at, closed_at from issues on conflict do nothing`)
	fillExec(t, conn, "asks", fmt.Sprintf(`insert into asks select r.* from generate_series(2, %d) n
		join measured_text x on x.k = n %% 500 join asks t on t.id = $1::uuid
		cross join lateral jsonb_populate_record(t, jsonb_build_object('id', md5('ask' || n)::uuid, 'issue_key', 'MEAS-' || 1 + (n::bigint * 7907) %% %d, 'question', x.txt,
			'search', x.ts::text, 'author', %s, 'created_at', %s)) r`, asks, issues, author(kinds[1]), stamp("n")), ask)
	fillExec(t, conn, "messages", fmt.Sprintf(`insert into messages select r.* from generate_series(2, %d) n
		join measured_text x on x.k = n %% 500 join messages t on t.id = $1::uuid
		cross join lateral jsonb_populate_record(t, jsonb_build_object('id', md5('message' || n)::uuid, 'issue_key', 'MEAS-' || 1 + (n::bigint * 7907) %% %d, 'body', x.txt,
			'search', x.ts::text, 'author', %s, 'created_at', %s)) r`, messages, issues, author(kinds[2]), stamp("n")), message)
	for kind, source := range map[string]string{
		"issue":   `select key as id, key as issue_key, created_by as author, created_at as at, title as text, search from issues where project_key = 'MEAS'`,
		"ask":     `select id::text as id, issue_key, author, created_at as at, question as text, search from asks`,
		"message": `select id::text as id, issue_key, author, created_at as at, body as text, search from messages`,
	} {
		fillExec(t, conn, "search_items of "+kind, `insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
			select $1, s.id, 'MEAS', s.issue_key, s.author, s.at, t.node_kind, s.id, '', s.text, coalesce(s.search, ''::tsvector) from (`+source+`) s
			cross join (select node_kind from search_items where kind = $1 limit 1) t order by s.at on conflict do nothing`, kind)
	}
	for _, kind := range kinds {
		owner, id := map[string]string{"issue": issue, "ask": ask, "message": message}[kind.name], "md5('"+kind.name+"' || n)::uuid::text"
		if kind.name == "issue" {
			id = "'MEAS-' || n"
		}
		fillExec(t, conn, "vectors of "+kind.name, fmt.Sprintf(`with made as materialized (
				select t.kind, replace(t.id, $1, %[1]s) as id, %[1]s as owner, x.txt as text, md5(x.txt) as hash, t.model, t.covers,
				       l2_normalize(a.v + b.v)::vector(1536) as embedding
				  from generate_series(2, %[2]d) n
				  cross join (select * from embeddings where kind = $2 and position($1 in id) > 0 and embedding is not null order by id limit 1) t
				  join measured_text x on x.k = n %% 500
				  cross join lateral (select ((n + %[3]d)::bigint * 7919) %% 1000000 as m) s
				  join measured_pool a on a.p = 1 and a.k = s.m %% 1000
				  join measured_pool b on b.p = 2 and b.k = s.m / 1000
			), stored as (
				insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
				select kind, id, text, hash, hash, model, embedding, now(), covers, 'MEAS' from made)
			insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
			select 'MEAS', kind, id, owner, 'user', model, embedding::halfvec(1536) from made`, id, kind.rows, kind.from), owner, kind.graph.VectorKind)
	}
	fillExec(t, conn, "vacuum", `vacuum (analyze)`)
	var partition string
	if err := conn.QueryRow(ctx, `select public.meaning_vectors_partition_name('MEAS')`).Scan(&partition); err != nil {
		t.Fatal(err)
	}
	fillExec(t, conn, "build settings", `set maintenance_work_mem = '4GB'; set max_parallel_maintenance_workers = 7`)
	for _, kind := range kinds {
		fillExec(t, conn, "graph of "+kind.name, fmt.Sprintf(`create index %s on public.%s using hnsw (%s %s) with (m = 16, ef_construction = 64) where %s`,
			store.MeaningGraphName(partition, kind.graph.Key), partition, kind.graph.Column, kind.graph.OpClass, kind.graph.Predicate))
	}
	markMeaningVectorGraphsResident(t, database)
	m := &keptMeasure{database: database, server: served.Server, issues: issues}
	if err := conn.QueryRow(ctx, `select l2_normalize(a.v + c.v)::real[] from measured_pool a, measured_pool c where a.p = 1 and a.k = 5 and c.p = 3 and c.k = 7`).Scan(&m.vector); err != nil {
		t.Fatalf("read the query's vector: %v", err)
	}
	var settings string
	if err := conn.QueryRow(ctx, `select string_agg(name || '=' || setting || coalesce(unit, ''), ' ' order by name) from pg_settings
		where name in ('shared_buffers', 'jit', 'max_parallel_workers_per_gather', 'max_parallel_workers', 'random_page_cost', 'effective_cache_size')`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	t.Logf("settings: %s", settings)
	graphs := []store.MeaningGraphKind{kinds[0].graph, kinds[1].graph, kinds[2].graph}
	reach, err := store.ReadMeaningReach(ctx, database.Pool, []string{"MEAS"}, graphs)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range kinds {
		t.Logf("reach %s %s: %+v", scale, kind.name, reach[kind.graph.Key]["MEAS"])
	}

	nobody := func(p *core.SearchParameters) { p.Author = "nobody" }
	for _, kind := range kinds {
		for _, scope := range []string{"MEAS", ""} {
			for _, memory := range []string{"4MB"} {
				if scope == "" && memory != "4MB" {
					continue
				}
				m.report(t, scale, kind, "nothing passes, work_mem "+memory, 0, scope, core.MeaningWalkItemForTest, int64(kind.rows), nobody, 3, memory, false)
			}
		}
		for _, size := range kind.sizes {
			by := map[string]func(p *core.SearchParameters){
				"author": func(p *core.SearchParameters) { p.Author = fmt.Sprintf("a%d", size) },
				"status": func(p *core.SearchParameters) {
					p.Status = fmt.Sprintf("s%d", kinds[0].sizes[min(slices.Index(kind.sizes, size), len(kinds[0].sizes)-1)])
				},
				"dates": func(p *core.SearchParameters) {
					since := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(kind.rows-size+1) * time.Second)
					p.Since = &since
				},
			}
			for _, filter := range []string{"author", "status", "dates"} {
				kept := m.count(t, kind, by[filter])
				plans := size == kind.most
				m.report(t, scale, kind, filter, kept, "MEAS", core.MeaningKeptItemForTest, int64(kind.rows), by[filter], 4, "4MB", plans)
				if kept > kind.most {
					m.report(t, scale, kind, filter+", no bound", kept, "MEAS", core.MeaningKeptItemForTest, math.MaxInt32, by[filter], 4, "4MB", false)
				}
				{
					m.report(t, scale, kind, filter, kept, "MEAS", core.MeaningWalkItemForTest, int64(kind.rows), by[filter], 3, "4MB", size == kind.most && filter == "author")
					m.report(t, scale, kind, filter, kept, "MEAS", core.MeaningExactItemForTest, int64(kind.rows), by[filter], 2, "4MB", size == kind.most && filter == "author")
				}
			}
		}
	}
	for _, list := range []struct{ name, sql string }{
		{"issues by author from issues", `select i.key as id from issues i where i.project_key = 'MEAS' and (i.created_by ->> 'id') = 'a200' limit 2001`},
		{"issues by author from search_items", `select s.id from search_items s where s.project_key = 'MEAS' and s.kind = 'issue' and (s.author ->> 'id') = 'a200' limit 2001`},
		{"issues by dates from issue_list_times", fmt.Sprintf(`select t.key as id from issue_list_times t where split_part(t.key, '-', 1) = 'MEAS' and t.updated_at >= %s limit 2001`, stamp(fmt.Sprint(issues-200)))},
		{"issues by dates from issues", fmt.Sprintf(`select i.key as id from issues i where i.project_key = 'MEAS' and i.updated_at >= %s limit 2001`, stamp(fmt.Sprint(issues-200)))},
	} {
		times := make([]float64, 5)
		for at := range times {
			times[at] = m.time(t, nil, list.sql)
		}
		plan := m.explain(t, nil, list.sql)
		t.Logf("LIST|%s|%s|min %.1f ms|median %.1f ms|%d pages\n%s", scale, list.name, slices.Min(times), median(times), plan.pages(), plan.outline(0))
	}
}

func median(times []float64) float64 {
	sorted := slices.Sorted(slices.Values(times))
	return sorted[len(sorted)/2]
}

func (m *keptMeasure) count(t *testing.T, kind *keptMeasured, set func(*core.SearchParameters)) int {
	t.Helper()
	parameters := core.SearchParameters{}
	set(&parameters)
	since := time.Unix(0, 0)
	if parameters.Since != nil {
		since = *parameters.Since
	}
	sql := map[string]string{
		"issue":   `select count(*) from issues i where i.project_key = 'MEAS' and ($1 = '' or i.created_by ->> 'id' = $1) and ($2 = '' or i.status = $2) and i.updated_at >= $3`,
		"ask":     `select count(*) from asks k join issues i on i.key = k.issue_key where ($1 = '' or k.author ->> 'id' = $1) and ($2 = '' or i.status = $2) and k.created_at >= $3`,
		"message": `select count(*) from messages k join issues i on i.key = k.issue_key where ($1 = '' or k.author ->> 'id' = $1) and ($2 = '' or i.status = $2) and k.created_at >= $3`,
	}[kind.name]
	var n int
	if err := m.database.Pool.QueryRow(t.Context(), sql, parameters.Author, parameters.Status, since).Scan(&n); err != nil {
		t.Fatalf("count the kept rows: %v", err)
	}
	return n
}

type measuredPlan struct {
	Type      string         `json:"Node Type"`
	Relation  string         `json:"Relation Name"`
	Index     string         `json:"Index Name"`
	CTE       string         `json:"CTE Name"`
	Subplan   string         `json:"Subplan Name"`
	Rows      float64        `json:"Actual Rows"`
	Loops     float64        `json:"Actual Loops"`
	Removed   float64        `json:"Rows Removed by Filter"`
	Total     float64        `json:"Actual Total Time"`
	Hit       int64          `json:"Shared Hit Blocks"`
	Read      int64          `json:"Shared Read Blocks"`
	Workers   int            `json:"Workers Launched"`
	Plans     []measuredPlan `json:"Plans"`
	Execution float64        `json:"-"`
}

func (p measuredPlan) pages() int64 { return p.Hit + p.Read }

func (p measuredPlan) outline(depth int) string {
	line := fmt.Sprintf("%s%s %s %s %s %s rows=%.0f loops=%.0f removed=%.0f ms=%.2f pages=%d", strings.Repeat("  ", depth), p.Type, p.Relation, p.Index, p.CTE, p.Subplan,
		p.Rows, p.Loops, p.Removed, p.Total*p.Loops, p.pages())
	for _, child := range p.Plans {
		line += "\n" + child.outline(depth+1)
	}
	return line
}

func (p measuredPlan) handed() float64 {
	if strings.HasSuffix(p.Index, "_hnsw") {
		return (p.Rows + p.Removed) * p.Loops
	}
	total := 0.0
	for _, child := range p.Plans {
		total += child.handed()
	}
	return total
}

func (m *keptMeasure) time(t *testing.T, settings []string, sql string, arguments ...any) float64 {
	t.Helper()
	elapsed, _ := m.run(t, settings, sql, arguments...)
	return elapsed
}

func (m *keptMeasure) run(t *testing.T, settings []string, sql string, arguments ...any) (float64, []string) {
	t.Helper()
	tx, err := m.database.Pool.BeginTx(t.Context(), core.PresentSearchTxForTest)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	for _, setting := range settings {
		if _, err := tx.Exec(t.Context(), setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	started := time.Now()
	rows, err := tx.Query(t.Context(), sql, arguments...)
	if err != nil {
		t.Fatalf("run: %v\n%s", err, sql)
	}
	var last []string
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		last = last[:0]
		for _, value := range values {
			last = append(last, fmt.Sprint(value))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("run: %v\n%s", err, sql)
	}
	return float64(time.Since(started).Microseconds()) / 1000, last
}

func (m *keptMeasure) explain(t *testing.T, settings []string, sql string, arguments ...any) measuredPlan {
	t.Helper()
	tx, err := m.database.Pool.BeginTx(t.Context(), core.PresentSearchTxForTest)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	for _, setting := range settings {
		if _, err := tx.Exec(t.Context(), setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(t.Context(), "explain (analyze, buffers, format json) "+sql, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain: %v\n%s", err, sql)
	}
	var plans []struct {
		Plan      measuredPlan `json:"Plan"`
		Execution float64      `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil {
		t.Fatal(err)
	}
	plans[0].Plan.Execution = plans[0].Execution
	return plans[0].Plan
}

func (m *keptMeasure) report(t *testing.T, scale string, kind *keptMeasured, what string, kept int, project string, item core.MeaningItemKindForTest, copies int64,
	set func(*core.SearchParameters), runs int, memory string, plans bool,
) {
	t.Helper()
	parameters := core.SearchParameters{Text: "measured", Project: project, Limit: 50,
		Viewer: model.Viewer{Person: "bob", Open: true, AnyPrivate: true, Sees: []string{"MEAS"}}, Who: model.Actor{Kind: "user", ID: "bob"}}
	set(&parameters)
	q := core.ServerNewMeaningQueueForTest(m.server, parameters, []*core.MeaningVectorArmKindForTest{kind.arm}, nil, time.Now().Add(time.Hour), embed.BedrockModel, nil)
	core.MeaningQueueSetVectorForTest(q, t.Context(), m.vector)
	one := core.NewMeaningItemForTest(core.MeaningItemFieldsForTest{Kind: item, Arm: kind.arm, Project: "MEAS", Copies: copies})
	statement := core.MeaningQueueStatementForTest(q, one)
	settings := core.SearchScanSettingsForTest(*core.SearchMeaningScanForTest, 10*time.Minute)
	settings = append(settings, "set local work_mem = '"+memory+"'")
	if item == core.MeaningWalkItemForTest {
		settings = append(settings, "set local hnsw.ef_search = "+core.MeaningQueueWalkSearchForTest(q, kind.arm), "set local enable_sort = off")
	}
	sql, arguments := core.MeaningItemStatementSqlForTest(&statement), core.MeaningQueueItemArgumentsForTest(q, statement, one)
	times := make([]float64, runs)
	var last []string
	for at := range times {
		times[at], last = m.run(t, settings, sql, arguments...)
	}
	answered := "null"
	var rows []json.RawMessage
	if len(last) == 2 && last[1] != "null" {
		if err := json.Unmarshal([]byte(last[1]), &rows); err != nil {
			t.Fatalf("read the answer %.200s: %v", last[1], err)
		}
		answered = fmt.Sprint(len(rows))
	}
	plan := m.explain(t, settings, sql, arguments...)
	scope := project
	if scope == "" {
		scope = "every project"
	}
	t.Logf("ROW|%s|%s|%s|%s|keeps %d|%s|flag %s|answered %s|first %.1f ms|min %.1f ms|median %.1f ms|analyzed %.1f ms|walk handed %.0f|%d pages", scale, kind.name, core.MeaningItemMarkerForTest[item], what,
		kept, scope, last[0], answered, times[0], slices.Min(times), median(times), plan.Execution, plan.handed(), plan.pages())
	if plans {
		t.Logf("PLAN|%s|%s|%s|%s|keeps %d\n%s", scale, kind.name, core.MeaningItemMarkerForTest[item], what, kept, plan.outline(0))
	}
}
