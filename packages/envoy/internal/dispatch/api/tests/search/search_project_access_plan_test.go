//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var planCorpusGrowingTables = []string{
	"issues", "artifacts", "artifact_versions", "document_search", "embeddings", "asks", "comments",
	"messages", "events", "search_text_versions", "graph_nodes", "graph_tuples",
}

func seedPlanCorpus(t *testing.T, f testserver.ProjectAccessFixture) {
	t.Helper()
	for _, table := range append([]string{"projects", "people"}, planCorpusGrowingTables...) {
		apitest.SeedExec(t, f.Database, "hold "+table+"'s statistics still",
			"alter table "+table+" set (autovacuum_enabled = false, toast.autovacuum_enabled = false)")
	}
	apitest.SeedExec(t, f.Database, "drop the fixture's crowd of one vector",
		`delete from embeddings e where e.kind = 'issue' and not exists (select from issues i where i.key = e.id)`)
	for _, project := range []string{"THIRD", "FOURTH"} {
		apitest.CreateInteractionIssue(t, f.Handler, project, "Routine seed", "Routine seed")
	}
	projects := "array['OPEN', 'THIRD', 'FOURTH']"
	if _, held := f.Items["VAULT"]; held {
		projects = "array['OPEN', 'VAULT', 'THIRD', 'FOURTH']"
	}
	for _, statement := range []string{
		`insert into issues (key, project_key, number, title, created_by, rank) select p || '-' || n, p, n, 'Routine survey ' || n, '{"kind":"user","id":"alice"}', 'U' || n
		   from unnest(` + projects + `) p cross join generate_series(2, 601) n`,
		`insert into comments (issue_key, author, body) select key, '{"kind":"user","id":"alice"}', 'Routine remark' from issues where number between 2 and 601`,
		`insert into asks (issue_key, author, question) select key, '{"kind":"user","id":"alice"}', 'Routine question' from issues where number between 2 and 601`,
		`insert into messages (issue_key, author, body) select key, '{"kind":"user","id":"alice"}', 'Routine message' from issues where number between 2 and 601`,
		`insert into artifacts (project_key, slug, name, kind, created_by) select p, 'sheet-' || n, 'Sheet ' || n, 'doc', '{"kind":"user","id":"alice"}'
		   from unnest(` + projects + `) p cross join generate_series(1, 600) n`,
		`insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, 'Routine survey notes', '[]' from artifacts where slug like 'sheet-%'`,
	} {
		apitest.SeedExec(t, f.Database, "the plan corpus", statement)
	}
	withEmbeddingsGraphsBuiltAfter(t, context.Background(), f.Database, func() {
		for _, rows := range []string{
			`select 'issue' as kind, key as id, project_key from issues where number between 2 and 601`,
			`select 'ask_part' as kind, 'ask/' || k.id || '#b1' as id, i.project_key from asks k join issues i on i.key = k.issue_key where i.number between 2 and 601`,
			`select 'message_block' as kind, 'message/' || m.id || '#b1' as id, i.project_key from messages m join issues i on i.key = m.issue_key where i.number between 2 and 601`,
			`select 'comment_block' as kind, 'comment/' || c.id || '#b1' as id, i.project_key from comments c join issues i on i.key = c.issue_key where i.number between 2 and 601`,
			`select 'document_block' as kind, a.id || '#b1' as id, a.project_key from artifacts a where slug like 'sheet-%'`,
		} {
			apitest.SeedExec(t, f.Database, "the plan corpus' vectors", `
				insert into embeddings (kind, id, project_key, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
				select z.kind, z.id, z.project_key, 'Routine', 'routine', 'routine', $1,
				       ('[' || z.similarity::text || ',' || repeat('0,', z.axis - 2)
				            || sqrt(1 - z.similarity * z.similarity)::text || repeat(',0', $2 - z.axis) || ']')::vector,
				       now(), array['b1']
				  from (select r.*, (3 + n % ($2 - 3))::int as axis, 0.05 + (n % 89) / 1000.0 as similarity
				          from (select source.*, row_number() over (order by source.id) as n from (`+rows+`) source) r) z
				on conflict (kind, id) do update set project_key = excluded.project_key, model = excluded.model, embedding = excluded.embedding,
					embedded_at = excluded.embedded_at, embedded_hash = excluded.embedded_hash, covers = excluded.covers`,
				api.ServerDepsForTest(f.Served).Embedder.Identity(), embed.Dimension)
		}
	})
	for _, row := range []struct {
		table, kind, event string
		seq                int
	}{{"issues", "issue", "issue.created", 1}, {"comments", "comment", "comment.created", 2}, {"asks", "ask", "ask.opened", 3}, {"messages", "message", "message.created", 4}} {
		owner, id, body := "x.issue_key", "x.id::text", "x.body"
		if row.table == "issues" {
			owner, id, body = "x.key", "x.key", "x.title"
		}
		if row.table == "asks" {
			body = "x.question || ' ' || ask_search_suffix(x.options, x.answer)"
		}
		from := row.table + " x join issues i on i.key = " + owner
		apitest.SeedExec(t, f.Database, "the plan corpus' events", fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select %s, %d, '%s', '{"kind":"user","id":"alice"}', to_jsonb(x), false from %s where i.number between 2 and 601`, owner, row.seq, row.event, from))
		apitest.SeedExec(t, f.Database, "the plan corpus' keyword versions", fmt.Sprintf(`insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
			select '%s', %s, %s, i.project_key, e.id, %d, e.created_at, %s, 'row', x.search from %s join events e on e.issue_key = %s and e.seq = %d
			 where i.number between 2 and 601 on conflict do nothing`, row.kind, id, owner, row.seq, body, from, owner, row.seq))
	}
	apitest.DrainThenAnalyze(t, t.Context(), f.Database, "vacuum analyze")
}

type planCorpusStatement struct {
	name, sql string
	arguments []any
	bm25Read  bool
	scan      []string
}

func planCorpusStatements(t *testing.T, f testserver.ProjectAccessFixture, viewer model.Viewer, severalProjects []string) []planCorpusStatement {
	t.Helper()
	identity := api.ServerDepsForTest(f.Served).Embedder.Identity()
	statements := core.SearchKindsStatementsForTest(core.SearchKindsForTest(0))
	versions := store.TextVersions{Cut: apitest.DatabaseCut(t, f.Database).Time()}
	who := model.Actor{Kind: "user", ID: "alice"}
	search := func(name, sql string, scope func(*core.SearchParametersForTest), meaning, present bool) planCorpusStatement {
		parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: apitest.ProjectAccessWord, Limit: core.SearchDefaultLimitForTest, Who: who, Viewer: viewer})
		if scope != nil {
			scope(&parameters)
		}
		arguments := core.SearchQueryArgumentsForTest(t.Context(), parameters)
		if meaning {
			arguments = core.SearchMeaningQueryArgumentsForTest(t.Context(), parameters, apitest.QueryVector(), identity)
		}
		if present {
			arguments = testserver.PresentSearchArguments(t, t.Context(), f.Database, parameters, arguments)
		}
		return planCorpusStatement{name: name, sql: sql, arguments: arguments}
	}
	one := func(p *core.SearchParametersForTest) { (*core.SearchParametersProjectForTest(p)) = "OPEN" }
	several := func(p *core.SearchParametersForTest) { (*core.SearchParametersProjectsForTest(p)) = severalProjects }
	until := func(p *core.SearchParametersForTest) {
		end := time.Now().UTC().Add(time.Hour)
		(*core.SearchParametersProjectForTest(p)), (*core.SearchParametersUntilForTest(p)) = "OPEN", &end
	}
	severalUntil := func(p *core.SearchParametersForTest) {
		end := time.Now().UTC().Add(time.Hour)
		(*core.SearchParametersProjectsForTest(p)), (*core.SearchParametersUntilForTest(p)) = severalProjects, &end
	}
	bm25 := func(name, sql string, path core.SearchBM25PathForTest, scope func(*core.SearchParametersForTest)) planCorpusStatement {
		p := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: apitest.ProjectAccessWord, Limit: core.SearchDefaultLimitForTest, Who: who, Viewer: viewer})
		if scope != nil {
			scope(&p)
		}
		engine, err := core.ReadSearchEngineForTest(context.Background(), f.Database.Pool, (*core.SearchParametersTextForTest(&p)))
		if err != nil {
			t.Fatalf("read the BM25 query: %v", err)
		}
		return planCorpusStatement{name: name, sql: sql, arguments: core.SearchBM25ReadArgumentsForTest(p, engine, core.SearchStatementsBm25ReadNamesForTest(statements)[path]), bm25Read: true,
			scan: core.SearchParametersReadScanForTest(p, nil)}
	}
	count := func(name, sql string, scope func(*core.SearchParametersForTest)) planCorpusStatement {
		p := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: apitest.ProjectAccessWord, Limit: core.SearchDefaultLimitForTest, Who: who, Viewer: viewer})
		if scope != nil {
			scope(&p)
		}
		engine, err := core.ReadSearchEngineForTest(context.Background(), f.Database.Pool, (*core.SearchParametersTextForTest(&p)))
		if err != nil {
			t.Fatalf("read the BM25 query: %v", err)
		}
		return planCorpusStatement{name: name, sql: sql, arguments: core.SearchBM25CountArgumentsForTest(p, engine), scan: core.SearchParametersCountScanForTest(p)}
	}
	whole := func(p *core.SearchParametersForTest) { (*core.SearchParametersStatusForTest(p)) = "triage" }
	related := func(name, sql, project string, meaning, excluding bool) planCorpusStatement {
		arguments := []any{"'" + apitest.ProjectAccessWord + "'", project, core.SuggestionSearchDepthForTest, apitest.ProjectAccessWord, core.HeadlineOptionsForTest, 0, contracts.SearchKindDepth, core.SearchFusionKForTest}
		if meaning {
			arguments = append(arguments, embed.Literal(apitest.QueryVector()), core.SearchMeaningFloorForTest, identity)
		}
		arguments = append(arguments, []string{apitest.ProjectAccessWord}, []float64{2.5})
		if excluding {
			arguments = append(arguments, []string{"OPEN-1"})
		}
		arguments = append(arguments, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer))
		return planCorpusStatement{name: name, sql: sql, arguments: core.AppendSearchOriginsForTest(t.Context(), arguments, false)}
	}
	cut := func(sql string) string {
		bound, err := asof.Bind(sql, asof.CutAt(versions.Cut))
		if err != nil {
			t.Fatalf("bind a statement to the cut: %v", err)
		}
		return bound
	}
	list := []planCorpusStatement{}
	for path, name := range []string{core.SearchBM25WideForTest: "wide", core.SearchBM25NarrowForTest: "narrow"} {
		list = append(list,
			bm25("bm25Read "+name, core.SearchStatementsBm25ReadForTest(statements)[path], core.SearchBM25PathForTest(path), one),
			bm25("bm25ReadSeveral "+name, core.SearchStatementsBm25ReadSeveralForTest(statements)[path], core.SearchBM25PathForTest(path), several),
			bm25("bm25ReadUntil "+name, core.SearchStatementsBm25ReadUntilForTest(statements)[path], core.SearchBM25PathForTest(path), until),
			bm25("bm25ReadSeveralUntil "+name, core.SearchStatementsBm25ReadSeveralUntilForTest(statements)[path], core.SearchBM25PathForTest(path), severalUntil))
	}
	list = append(list,
		count("bm25Count", core.SearchStatementsBm25CountForTest(statements), nil),
		count("bm25CountOne", core.SearchStatementsBm25CountForTest(statements), one),
		count("bm25CountSeveral", core.SearchStatementsBm25CountSeveralForTest(statements), several),
		count("bm25CountUntil", core.SearchStatementsBm25CountUntilForTest(statements), until),
		count("bm25CountSeveralUntil", core.SearchStatementsBm25CountSeveralUntilForTest(statements), severalUntil),
		search("keyword", core.SearchStatementsKeywordForTest(statements), nil, false, true),
		search("keywordOne", core.SearchStatementsKeywordForTest(statements), one, false, true),
		search("keywordSeveral", core.SearchStatementsKeywordSeveralForTest(statements), several, false, true),
		search("keywordUntil", core.SearchStatementsKeywordUntilForTest(statements), until, false, true),
		search("keywordSeveralUntil", core.SearchStatementsKeywordSeveralUntilForTest(statements), severalUntil, false, true),
		search("meaningEvery", core.SearchStatementsMeaningEveryForTest(statements), nil, true, true),
		search("meaningScoped", core.SearchStatementsMeaningScopedForTest(statements), one, true, true),
		search("meaningJoined", core.SearchStatementsMeaningJoinedForTest(statements), one, true, true),
		search("meaningSeveral", core.SearchStatementsMeaningSeveralForTest(statements), several, true, true),
		search("meaningSeveralJoined", core.SearchStatementsMeaningSeveralJoinedForTest(statements), several, true, true),
		search("meaningJoinedUntil", core.SearchStatementsMeaningJoinedUntilForTest(statements), until, true, true),
		search("meaningSeveralJoinedUntil", core.SearchStatementsMeaningSeveralJoinedUntilForTest(statements), severalUntil, true, true),
		related("relatedKeyword", core.RelatedKeywordQueryForTest, "OPEN", false, false),
		related("relatedKeywordExcluding", core.RelatedKeywordExcludingQueryForTest, "OPEN", false, true),
		related("relatedMeaning", core.RelatedMeaningQueryForTest, "", true, false),
		related("relatedMeaningScoped", core.RelatedMeaningScopedQueryForTest, "OPEN", true, false),
		related("relatedMeaningExcluding", core.RelatedMeaningExcludingQueryForTest, "", true, true),
		related("relatedMeaningScopedExcluding", core.RelatedMeaningScopedExcludingQueryForTest, "OPEN", true, true),
		planCorpusStatement{name: "relatedOtherProjects", sql: core.RelatedOtherProjectsSQLForTest, arguments: core.RelatedOtherProjectsArgumentsForTest(apitest.QueryVector(), "OPEN", identity, viewer)},
	)
	for _, ranked := range []bool{false, true} {
		suffix, filter := "Whole", whole
		if ranked {
			suffix, filter = "Ranked", nil
		}
		list = append(list,
			search("pastKeyword"+suffix, cut(core.SearchAsOfQueryForTest(versions, ranked, 0)), filter, false, false),
			search("pastMeaning"+suffix, cut(core.SearchAsOfMeaningQueryForTest(versions, ranked, 0)), filter, true, false),
			search("pastMeaningScoped"+suffix, cut(core.SearchAsOfMeaningScopedQueryForTest(versions, ranked, 0)), func(p *core.SearchParametersForTest) {
				one(p)
				if filter != nil {
					filter(p)
				}
			}, true, false),
		)
	}
	return list
}

type planCorpusReads struct {
	table   map[string]int
	whole   map[string]int
	buffers int
	nodes   []planCorpusNodeRead
}

type planCorpusNodeRead struct {
	line, relation string
	own            int
}

func readPlanCorpusStatement(t *testing.T, connection *pgxpool.Conn, name string, statement planCorpusStatement, sql, mode string) planCorpusReads {
	t.Helper()
	ctx := context.Background()
	var types, literals []string
	if !statement.bm25Read {
		types, literals = apitest.StatementLiterals(t, connection, sql, statement.arguments)
	}
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of %s: %v", name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range append(append([]string{}, (*core.SearchMeaningScanForTest)...), "set local jit = off", "set local plan_cache_mode = force_"+mode+"_plan") {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	for _, setting := range statement.scan {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	run, arguments := sql, statement.arguments
	if !statement.bm25Read {
		if _, err := tx.Exec(ctx, "prepare plan_corpus_read("+strings.Join(types, ", ")+") as "+sql); err != nil {
			t.Fatalf("prepare %s: %v", name, err)
		}
		defer func() { _, _ = tx.Exec(ctx, "deallocate plan_corpus_read") }()
		run, arguments = "execute plan_corpus_read("+strings.Join(literals, ", ")+")", nil
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, timing off, format json) "+run, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v", name, err)
	}
	var plans []struct {
		Plan planCorpusNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the plan of %s: %v", name, err)
	}
	reads := planCorpusReads{table: map[string]int{}, whole: map[string]int{}, buffers: plans[0].Plan.SharedHit + plans[0].Plan.SharedRead}
	var walk func(node planCorpusNode, depth int)
	walk = func(node planCorpusNode, depth int) {
		own := node.SharedHit + node.SharedRead
		for _, child := range node.Plans {
			own -= child.SharedHit + child.SharedRead
		}
		on := ""
		if node.Relation != "" {
			on = " on " + node.Relation
		}
		if node.Index != "" {
			on += " using " + node.Index
		}
		reads.nodes = append(reads.nodes, planCorpusNodeRead{relation: node.Relation, own: own,
			line: fmt.Sprintf("%s%s%s: %d shared buffers of its own, %d with its children, %.0f loops, %.0f rows",
				strings.Repeat("  ", depth), node.NodeType, on, own, node.SharedHit+node.SharedRead, node.Loops, node.Rows)})
		for _, child := range node.Plans {
			walk(child, depth+1)
		}
		for _, table := range planCorpusGrowingTables {
			if node.Relation == table {
				reads.table[table] += max(own, 0)
				if node.NodeType == "Seq Scan" {
					reads.whole[table]++
				}
			}
		}
	}
	walk(plans[0].Plan, 0)
	return reads
}

type planCorpusNode struct {
	NodeType   string           `json:"Node Type"`
	Relation   string           `json:"Relation Name"`
	Index      string           `json:"Index Name"`
	SharedHit  int              `json:"Shared Hit Blocks"`
	SharedRead int              `json:"Shared Read Blocks"`
	Loops      float64          `json:"Actual Loops"`
	Rows       float64          `json:"Actual Rows"`
	Plans      []planCorpusNode `json:"Plans"`
}

// TestTheProjectAccessTestsKeepEachStatementsPlan compares the buffers each statement reads
// with and without its access tests. Page statements use generic and custom plans; BM25 reads use
// the simple protocol and the same scan settings as production. For a reader of every project,
// each growing table and the whole statement may read at most a quarter more shared buffers than
// without the tests, beside a margin of 64 for the tests' own reads. A plan may read a table
// another way than the statement without the tests, provided it does not read more of it. Written
// as a coalesce or a case, an access test is priced as passing half the rows, which can make the
// planner trade owner reads by primary key for whole reads of issues, artifacts and embeddings.
//
// bob, who may not read VAULT, pays for nothing but the rows he may read: each statement reads, for
// him, no more than a quarter more shared buffers, beside 64, than a reader of every project reads
// running the same search narrowed to the projects bob may read - the same statement and
// arguments, a search of several projects naming only those of OPEN and VAULT bob may read. A
// search naming several projects binds only those of them the caller may read (projectArgument),
// a window arm of the unjoined shapes drops a window of a project he may not read on its own label
// before it reads the window's owner (searchLabelReadable), and a post's project at a cut is its
// keyword version's own (searchAsOfVersionThen), not a read of its issue. A walk whose limit the
// readable rows do not fill still comes back short and sorts them exactly a second time
// (searchMeaningCandidates), for bob as for any reader whose candidates do not fill it.
//
// The counts are only the plans' while nothing else changes the server: the seed turns autovacuum
// off on the corpus's tables and analyzes once the corpus is drained (seedPlanCorpus), and the test
// runs in a Bazel part of its own, on a Postgres no other test's DDL reaches (ACCESS_PLAN,
// BUILD.bazel). While another database on the same server ran DDL, the statement with its access
// tests read 817 shared buffers where it reads 606. Each BM25 statement is read once before its
// measured reads: a connection's first BM25 read reads some 350 shared buffers more than the same
// read again, in its probe's text-search calls, which would count against whichever read came first.
//
// Where a read fails a bound, the test logs each node of both reads' plans with the shared
// buffers it read itself, beside each read run again at once (logPlanCorpusReads), so a failure
// names the node and relation that took the buffers and whether a second run reads them too. A
// control covers it: an unindexed lookup of issues planted in the one-project BM25 read must fail
// the bound.
func TestTheProjectAccessTestsKeepEachStatementsPlan(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	seedPlanCorpus(t, f)
	ctx := context.Background()
	viewer, err := access.Resolve(ctx, f.Database.Pool, model.BrowserActor("alice"))
	if err != nil {
		t.Fatalf("resolve what alice may read: %v", err)
	}
	restricted, err := access.Resolve(ctx, f.Database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve what bob may read: %v", err)
	}
	connection, err := f.Database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	named := []string{"OPEN", "VAULT"}
	bobReads := slices.DeleteFunc(slices.Clone(named), func(project string) bool { return !slices.Contains(restricted.Sees, project) })
	if len(bobReads) != 1 {
		t.Fatalf("bob reads %v of %v, want OPEN alone, which the narrowed search names", bobReads, named)
	}
	forBob, narrowed := map[string]planCorpusStatement{}, map[string]planCorpusStatement{}
	for _, statement := range planCorpusStatements(t, f, restricted, named) {
		forBob[statement.name] = statement
	}
	for _, statement := range planCorpusStatements(t, f, viewer, bobReads) {
		narrowed[statement.name] = statement
	}
	for _, statement := range planCorpusStatements(t, f, viewer, named) {
		t.Run(statement.name, func(t *testing.T) {
			t.Parallel()
			connection, err := f.Database.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatalf("acquire a connection for %s: %v", statement.name, err)
			}
			defer connection.Release()
			if !strings.Contains(statement.sql, core.SearchAccessTestMarkerForTest) {
				t.Fatalf("%s binds no access test, so this check reads it beside itself", statement.name)
			}
			without := strings.ReplaceAll(statement.sql, core.SearchAccessTestMarkerForTest+"(", core.SearchAccessTestMarkerForTest+"(true or ")
			bob, readable := forBob[statement.name], narrowed[statement.name]
			modes := []string{"generic", "custom"}
			if statement.bm25Read {
				modes = []string{"custom"}
				readPlanCorpusStatement(t, connection, statement.name+" before its measured reads", statement, without, "custom")
			}
			for _, mode := range modes {
				with := readPlanCorpusStatement(t, connection, statement.name, statement, statement.sql, mode)
				bare := readPlanCorpusStatement(t, connection, statement.name+" without its access tests", statement, without, mode)
				restrictedReads := readPlanCorpusStatement(t, connection, statement.name+" for bob", bob, bob.sql, mode)
				readableReads := readPlanCorpusStatement(t, connection, statement.name+" narrowed to bob's projects", readable, readable.sql, mode)
				if requirePlanCorpusAccessBound(t, statement.name, mode, with, bare) {
					logPlanCorpusReads(t, statement.name+", "+mode+" plan, with its access tests", with,
						readPlanCorpusStatement(t, connection, statement.name+" again", statement, statement.sql, mode))
					logPlanCorpusReads(t, statement.name+", "+mode+" plan, without its access tests", bare,
						readPlanCorpusStatement(t, connection, statement.name+" without its access tests again", statement, without, mode))
				}
				if restrictedReads.buffers > readableReads.buffers*5/4+64 {
					t.Errorf("%s, %s plan: reads %d shared buffers for bob, and %d for the reader of every project narrowed to bob's projects",
						statement.name, mode, restrictedReads.buffers, readableReads.buffers)
					logPlanCorpusReads(t, statement.name+", "+mode+" plan, for bob", restrictedReads,
						readPlanCorpusStatement(t, connection, statement.name+" for bob again", bob, bob.sql, mode))
					logPlanCorpusReads(t, statement.name+", "+mode+" plan, narrowed to bob's projects", readableReads,
						readPlanCorpusStatement(t, connection, statement.name+" narrowed to bob's projects again", readable, readable.sql, mode))
				}
				t.Logf("%s, %s plan: %d shared buffers, %d without its access tests, %d for bob, %d narrowed to bob's projects; whole scans %v, %v without",
					statement.name, mode, with.buffers, bare.buffers, restrictedReads.buffers, readableReads.buffers, with.whole, bare.whole)
			}
		})
	}
	t.Run("the buffer bound with an unindexed lookup planted on the wide path", func(t *testing.T) {
		const path = core.SearchBM25WideForTest
		parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: apitest.ProjectAccessWord, Project: "OPEN", Limit: core.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: viewer})
		engine, err := core.ReadSearchEngineForTest(ctx, f.Database.Pool, (*core.SearchParametersTextForTest(&parameters)))
		if err != nil {
			t.Fatalf("read the BM25 query: %v", err)
		}
		statements := core.SearchParametersStatementsForTest(parameters)
		arguments := core.SearchBM25ReadArgumentsForTest(parameters, engine, core.SearchStatementsBm25ReadNamesForTest(statements)[path])
		planted := planCorpusStatement{name: "bm25Read with an unindexed lookup planted", bm25Read: true, arguments: arguments, scan: core.SearchParametersReadScanForTest(parameters, nil),
			sql: bm25ReadReplacingOwnerFilter(t, core.SearchStatementsBm25ReadForTest(statements)[path], func(filter string) string {
				return strings.Replace(filter, "i.key = s.id and ",
					"i.key = s.id and exists (select from issues plan_bound_control where plan_bound_control.title = s.text offset 0) and ", 1)
			})}
		original := planCorpusStatement{name: "bm25Read", sql: core.SearchStatementsBm25ReadForTest(statements)[path], arguments: arguments, bm25Read: true, scan: core.SearchParametersReadScanForTest(parameters, nil)}
		without := strings.ReplaceAll(original.sql, core.SearchAccessTestMarkerForTest+"(", core.SearchAccessTestMarkerForTest+"(true or ")
		with := readPlanCorpusStatement(t, connection, planted.name, planted, planted.sql, "custom")
		bare := readPlanCorpusStatement(t, connection, "bm25Read without its access tests", original, without, "custom")
		log := &planCorpusLog{TB: t}
		if !requirePlanCorpusAccessBound(log, planted.name, "custom", with, bare) {
			t.Fatalf("the control passed the bound: %d shared buffers, %d without the access tests and the lookup", with.buffers, bare.buffers)
		}
	})
}

type planCorpusLog struct {
	testing.TB
	lines []string
}

func (l *planCorpusLog) Helper() {}

func (l *planCorpusLog) Errorf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *planCorpusLog) Logf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func logPlanCorpusReads(tb testing.TB, name string, failed, again planCorpusReads) {
	tb.Helper()
	for _, run := range []struct {
		which string
		reads planCorpusReads
	}{{"the run that failed", failed}, {"the same read again", again}} {
		lines := make([]string, len(run.reads.nodes))
		for i, node := range run.reads.nodes {
			lines[i] = node.line
		}
		tb.Logf("%s, %s, %d shared buffers:\n%s", name, run.which, run.reads.buffers, strings.Join(lines, "\n"))
	}
}

func requirePlanCorpusAccessBound(tb testing.TB, name, mode string, with, bare planCorpusReads) bool {
	tb.Helper()
	failed := false
	for _, table := range planCorpusGrowingTables {
		if with.table[table] > bare.table[table]*5/4+64 {
			failed = true
			tb.Errorf("%s, %s plan: reads %d shared buffers of %s (%d scans of it whole), and %d (%d) without its access tests",
				name, mode, with.table[table], table, with.whole[table], bare.table[table], bare.whole[table])
		}
	}
	if with.buffers > bare.buffers*5/4+64 {
		failed = true
		tb.Errorf("%s, %s plan: reads %d shared buffers, and %d without its access tests", name, mode, with.buffers, bare.buffers)
	}
	return failed
}
