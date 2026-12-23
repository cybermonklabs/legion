package api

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
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var planCorpusGrowingTables = []string{
	"issues", "artifacts", "artifact_versions", "document_search", "embeddings", "asks", "comments",
	"messages", "events", "search_text_versions", "graph_nodes", "graph_tuples",
}

func seedPlanCorpus(t *testing.T, f projectAccessFixture) {
	t.Helper()
	for _, table := range append([]string{"projects", "people"}, planCorpusGrowingTables...) {
		seedExec(t, f.database, "hold "+table+"'s statistics still",
			"alter table "+table+" set (autovacuum_enabled = false, toast.autovacuum_enabled = false)")
	}
	seedExec(t, f.database, "drop the fixture's crowd of one vector",
		`delete from embeddings e where e.kind = 'issue' and not exists (select from issues i where i.key = e.id)`)
	for _, project := range []string{"THIRD", "FOURTH"} {
		createInteractionIssue(t, f.handler, project, "Routine seed", "Routine seed")
	}
	projects := "array['OPEN', 'THIRD', 'FOURTH']"
	if _, held := f.items["VAULT"]; held {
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
		seedExec(t, f.database, "the plan corpus", statement)
	}
	withEmbeddingsGraphsBuiltAfter(t, context.Background(), f.database, func() {
		for _, rows := range []string{
			`select 'issue' as kind, key as id, project_key from issues where number between 2 and 601`,
			`select 'ask_part' as kind, 'ask/' || k.id || '#b1' as id, i.project_key from asks k join issues i on i.key = k.issue_key where i.number between 2 and 601`,
			`select 'message_block' as kind, 'message/' || m.id || '#b1' as id, i.project_key from messages m join issues i on i.key = m.issue_key where i.number between 2 and 601`,
			`select 'comment_block' as kind, 'comment/' || c.id || '#b1' as id, i.project_key from comments c join issues i on i.key = c.issue_key where i.number between 2 and 601`,
			`select 'document_block' as kind, a.id || '#b1' as id, a.project_key from artifacts a where slug like 'sheet-%'`,
		} {
			seedExec(t, f.database, "the plan corpus' vectors", `
				insert into embeddings (kind, id, project_key, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
				select z.kind, z.id, z.project_key, 'Routine', 'routine', 'routine', $1,
				       (select ('[' || string_agg(case when d = 1 then z.similarity::text
				                                       when d = 3 + z.n % ($2 - 3) then sqrt(1 - z.similarity * z.similarity)::text
				                                       else '0' end, ',' order by d) || ']')::vector
				          from generate_series(1, $2) d),
				       now(), array['b1']
				  from (select r.*, row_number() over (order by r.id) as n, 0.05 + (row_number() over (order by r.id) % 89) / 1000.0 as similarity
				          from (`+rows+`) r) z
				on conflict (kind, id) do update set project_key = excluded.project_key, model = excluded.model, embedding = excluded.embedding,
					embedded_at = excluded.embedded_at, embedded_hash = excluded.embedded_hash, covers = excluded.covers`,
				f.served.deps.Embedder.Identity(), embed.Dimension)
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
		seedExec(t, f.database, "the plan corpus' events", fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
			select %s, %d, '%s', '{"kind":"user","id":"alice"}', to_jsonb(x), false from %s where i.number between 2 and 601`, owner, row.seq, row.event, from))
		seedExec(t, f.database, "the plan corpus' keyword versions", fmt.Sprintf(`insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
			select '%s', %s, %s, i.project_key, e.id, %d, e.created_at, %s, 'row', x.search from %s join events e on e.issue_key = %s and e.seq = %d
			 where i.number between 2 and 601 on conflict do nothing`, row.kind, id, owner, row.seq, body, from, owner, row.seq))
	}
	drainThenAnalyze(t, t.Context(), f.database, "vacuum analyze")
}

type planCorpusStatement struct {
	name, sql string
	arguments []any
	bm25Read  bool
	scan      []string
}

func planCorpusStatements(t *testing.T, f projectAccessFixture, viewer model.Viewer, severalProjects []string) []planCorpusStatement {
	t.Helper()
	identity := f.served.deps.Embedder.Identity()
	statements := searchKinds(0).statements()
	versions := store.TextVersions{Cut: databaseCut(t, f.database).Time()}
	who := model.Actor{Kind: "user", ID: "alice"}
	search := func(name, sql string, scope func(*searchParameters), meaning, present bool) planCorpusStatement {
		parameters := searchParameters{text: projectAccessWord, limit: searchDefaultLimit, who: who, viewer: viewer}
		if scope != nil {
			scope(&parameters)
		}
		arguments := searchQueryArguments(t.Context(), parameters)
		if meaning {
			arguments = searchMeaningQueryArguments(t.Context(), parameters, queryVector(), identity)
		}
		if present {
			arguments = presentSearchArguments(t, t.Context(), f.database, parameters, arguments)
		}
		return planCorpusStatement{name: name, sql: sql, arguments: arguments}
	}
	one := func(p *searchParameters) { p.project = "OPEN" }
	several := func(p *searchParameters) { p.projects = severalProjects }
	until := func(p *searchParameters) {
		end := time.Now().UTC().Add(time.Hour)
		p.project, p.until = "OPEN", &end
	}
	severalUntil := func(p *searchParameters) {
		end := time.Now().UTC().Add(time.Hour)
		p.projects, p.until = severalProjects, &end
	}
	bm25 := func(name, sql string, path searchBM25Path, scope func(*searchParameters)) planCorpusStatement {
		p := searchParameters{text: projectAccessWord, limit: searchDefaultLimit, who: who, viewer: viewer}
		if scope != nil {
			scope(&p)
		}
		engine, err := readSearchEngine(context.Background(), f.database.Pool, p.text)
		if err != nil {
			t.Fatalf("read the BM25 query: %v", err)
		}
		return planCorpusStatement{name: name, sql: sql, arguments: searchBM25ReadArguments(p, engine, statements.bm25ReadNames[path]), bm25Read: true,
			scan: p.readScan(nil)}
	}
	count := func(name, sql string, scope func(*searchParameters)) planCorpusStatement {
		p := searchParameters{text: projectAccessWord, limit: searchDefaultLimit, who: who, viewer: viewer}
		if scope != nil {
			scope(&p)
		}
		engine, err := readSearchEngine(context.Background(), f.database.Pool, p.text)
		if err != nil {
			t.Fatalf("read the BM25 query: %v", err)
		}
		return planCorpusStatement{name: name, sql: sql, arguments: searchBM25CountArguments(p, engine), scan: p.countScan()}
	}
	whole := func(p *searchParameters) { p.status = "triage" }
	related := func(name, sql, project string, meaning, excluding bool) planCorpusStatement {
		arguments := []any{"'" + projectAccessWord + "'", project, suggestionSearchDepth, projectAccessWord, headlineOptions, 0, contracts.SearchKindDepth, searchFusionK}
		if meaning {
			arguments = append(arguments, embed.Literal(queryVector()), searchMeaningFloor, identity)
		}
		arguments = append(arguments, []string{projectAccessWord}, []float64{2.5})
		if excluding {
			arguments = append(arguments, []string{"OPEN-1"})
		}
		arguments = append(arguments, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer))
		return planCorpusStatement{name: name, sql: sql, arguments: appendSearchOrigins(t.Context(), arguments, false)}
	}
	cut := func(sql string) string {
		bound, err := asof.Bind(sql, asof.CutAt(versions.Cut))
		if err != nil {
			t.Fatalf("bind a statement to the cut: %v", err)
		}
		return bound
	}
	list := []planCorpusStatement{}
	for path, name := range []string{searchBM25Wide: "wide", searchBM25Narrow: "narrow"} {
		list = append(list,
			bm25("bm25Read "+name, statements.bm25Read[path], searchBM25Path(path), one),
			bm25("bm25ReadSeveral "+name, statements.bm25ReadSeveral[path], searchBM25Path(path), several),
			bm25("bm25ReadUntil "+name, statements.bm25ReadUntil[path], searchBM25Path(path), until),
			bm25("bm25ReadSeveralUntil "+name, statements.bm25ReadSeveralUntil[path], searchBM25Path(path), severalUntil))
	}
	list = append(list,
		count("bm25Count", statements.bm25Count, nil),
		count("bm25CountOne", statements.bm25Count, one),
		count("bm25CountSeveral", statements.bm25CountSeveral, several),
		count("bm25CountUntil", statements.bm25CountUntil, until),
		count("bm25CountSeveralUntil", statements.bm25CountSeveralUntil, severalUntil),
		search("keyword", statements.keyword, nil, false, true),
		search("keywordOne", statements.keyword, one, false, true),
		search("keywordSeveral", statements.keywordSeveral, several, false, true),
		search("keywordUntil", statements.keywordUntil, until, false, true),
		search("keywordSeveralUntil", statements.keywordSeveralUntil, severalUntil, false, true),
		search("meaningEvery", statements.meaningEvery, nil, true, true),
		search("meaningScoped", statements.meaningScoped, one, true, true),
		search("meaningJoined", statements.meaningJoined, one, true, true),
		search("meaningSeveral", statements.meaningSeveral, several, true, true),
		search("meaningSeveralJoined", statements.meaningSeveralJoined, several, true, true),
		search("meaningJoinedUntil", statements.meaningJoinedUntil, until, true, true),
		search("meaningSeveralJoinedUntil", statements.meaningSeveralJoinedUntil, severalUntil, true, true),
		related("relatedKeyword", relatedKeywordQuery, "OPEN", false, false),
		related("relatedKeywordExcluding", relatedKeywordExcludingQuery, "OPEN", false, true),
		related("relatedMeaning", relatedMeaningQuery, "", true, false),
		related("relatedMeaningScoped", relatedMeaningScopedQuery, "OPEN", true, false),
		related("relatedMeaningJoined", relatedMeaningJoinedQuery, "OPEN", true, false),
		related("relatedMeaningExcluding", relatedMeaningExcludingQuery, "", true, true),
		related("relatedMeaningScopedExcluding", relatedMeaningScopedExcludingQuery, "OPEN", true, true),
		related("relatedMeaningJoinedExcluding", relatedMeaningJoinedExcludingQuery, "OPEN", true, true),
		planCorpusStatement{name: "relatedOtherProjects", sql: relatedOtherProjectsSQL, arguments: relatedOtherProjectsArguments(queryVector(), "OPEN", identity, viewer)},
	)
	for _, ranked := range []bool{false, true} {
		suffix, filter := "Whole", whole
		if ranked {
			suffix, filter = "Ranked", nil
		}
		list = append(list,
			search("pastKeyword"+suffix, cut(searchAsOfQuery(versions, ranked, 0)), filter, false, false),
			search("pastMeaning"+suffix, cut(searchAsOfMeaningQuery(versions, ranked, 0)), filter, true, false),
			search("pastMeaningScoped"+suffix, cut(searchAsOfMeaningScopedQuery(versions, ranked, 0)), func(p *searchParameters) {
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
	unkeyed map[string]int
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
		types, literals = statementLiterals(t, connection, sql, statement.arguments)
	}
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of %s: %v", name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range append(append([]string{}, searchMeaningScan...), "set local jit = off", "set local plan_cache_mode = force_"+mode+"_plan") {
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
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+run, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v", name, err)
	}
	var plans []struct {
		Plan planCorpusNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the plan of %s: %v", name, err)
	}
	reads := planCorpusReads{table: map[string]int{}, whole: map[string]int{}, unkeyed: map[string]int{}, buffers: plans[0].Plan.SharedHit + plans[0].Plan.SharedRead}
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
				if strings.HasPrefix(node.NodeType, "Index") && node.IndexCond == "" {
					reads.unkeyed[table]++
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
	IndexCond  string           `json:"Index Cond"`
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
// tests read 817 shared buffers where it reads 606.
//
// Where a read fails a bound, the test logs each node of both reads' plans with the shared
// buffers it read itself, beside each read run again at once (logPlanCorpusReads), so a failure
// names the node and relation that took the buffers and whether a second run reads them too. Two
// controls cover it: the whole statement's bound alone must fail at 817 shared buffers against 595,
// and an unindexed lookup of issues planted in the one-project BM25 read must fail the bound, with
// each run's log naming its node on issues that read most.
func TestTheProjectAccessTestsKeepEachStatementsPlan(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	seedPlanCorpus(t, f)
	ctx := context.Background()
	viewer, err := access.Resolve(ctx, f.database.Pool, model.BrowserActor("alice"))
	if err != nil {
		t.Fatalf("resolve what alice may read: %v", err)
	}
	restricted, err := access.Resolve(ctx, f.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve what bob may read: %v", err)
	}
	connection, err := f.database.Pool.Acquire(ctx)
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
			if !strings.Contains(statement.sql, searchAccessTestMarker) {
				t.Fatalf("%s binds no access test, so this check reads it beside itself", statement.name)
			}
			without := strings.ReplaceAll(statement.sql, searchAccessTestMarker+"(", searchAccessTestMarker+"(true or ")
			bob, readable := forBob[statement.name], narrowed[statement.name]
			modes := []string{"generic", "custom"}
			if statement.bm25Read {
				modes = []string{"custom"}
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
				if statement.bm25Read {
					requireBM25OwnerIndexes(t, statement.name, with)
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
	t.Run("bm25Read with an unindexed owner lookup on the wide path", func(t *testing.T) {
		const path = searchBM25Wide
		parameters := searchParameters{text: projectAccessWord, project: "OPEN", limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: viewer}
		engine, err := readSearchEngine(ctx, f.database.Pool, parameters.text)
		if err != nil {
			t.Fatalf("read the BM25 query: %v", err)
		}
		statements := parameters.statements()
		mutated := bm25ReadReplacingOwnerFilter(t, statements.bm25Read[path], func(filter string) string {
			return strings.Replace(filter, "i.key = s.id and ",
				"i.key = s.id and exists (select from issues plan_guard_control where plan_guard_control.title = s.text offset 0) and ", 1)
		})
		statement := planCorpusStatement{name: "bm25Read with an unindexed owner lookup", sql: mutated,
			arguments: searchBM25ReadArguments(parameters, engine, statements.bm25ReadNames[path]), bm25Read: true, scan: parameters.readScan(nil)}
		control := readPlanCorpusStatement(t, connection, statement.name, statement, statement.sql, "custom")
		explaintest.RequireControlFails(t, statement.name, "the control", "the indexed owner lookup check", nil, func(tb testing.TB) {
			requireBM25OwnerIndexes(tb, statement.name, control)
		})
	})
	t.Run("the whole statement's bound alone, as run 49608349533 read pastKeywordWhole", func(t *testing.T) {
		log := &planCorpusLog{TB: t}
		if !requirePlanCorpusAccessBound(log, "pastKeywordWhole", "custom", planCorpusReads{buffers: 817}, planCorpusReads{buffers: 595}) {
			t.Errorf("the bound passed 817 shared buffers against 595 without the access tests, so such a read logs no node")
		}
		if len(log.lines) != 1 || !strings.Contains(log.lines[0], "reads 817 shared buffers, and 595 without its access tests") {
			t.Errorf("the bound wrote %q, want the whole statement's failure alone", log.lines)
		}
	})
	t.Run("the buffer bound with an unindexed lookup planted on the wide path", func(t *testing.T) {
		const path = searchBM25Wide
		parameters := searchParameters{text: projectAccessWord, project: "OPEN", limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: viewer}
		engine, err := readSearchEngine(ctx, f.database.Pool, parameters.text)
		if err != nil {
			t.Fatalf("read the BM25 query: %v", err)
		}
		statements := parameters.statements()
		arguments := searchBM25ReadArguments(parameters, engine, statements.bm25ReadNames[path])
		planted := planCorpusStatement{name: "bm25Read with an unindexed lookup planted", bm25Read: true, arguments: arguments, scan: parameters.readScan(nil),
			sql: bm25ReadReplacingOwnerFilter(t, statements.bm25Read[path], func(filter string) string {
				return strings.Replace(filter, "i.key = s.id and ",
					"i.key = s.id and exists (select from issues plan_bound_control where plan_bound_control.title = s.text offset 0) and ", 1)
			})}
		original := planCorpusStatement{name: "bm25Read", sql: statements.bm25Read[path], arguments: arguments, bm25Read: true, scan: parameters.readScan(nil)}
		without := strings.ReplaceAll(original.sql, searchAccessTestMarker+"(", searchAccessTestMarker+"(true or ")
		with := readPlanCorpusStatement(t, connection, planted.name, planted, planted.sql, "custom")
		bare := readPlanCorpusStatement(t, connection, "bm25Read without its access tests", original, without, "custom")
		log := &planCorpusLog{TB: t}
		if !requirePlanCorpusAccessBound(log, planted.name, "custom", with, bare) {
			t.Fatalf("the control passed the bound: %d shared buffers, %d without the access tests and the lookup", with.buffers, bare.buffers)
		}
		again := readPlanCorpusStatement(t, connection, planted.name+" again", planted, planted.sql, "custom")
		logPlanCorpusReads(log, planted.name, with, again)
		if extra, onIssues := with.buffers-bare.buffers, with.own("issues")-bare.own("issues"); onIssues < extra/2 {
			t.Errorf("the plan's nodes on issues read %d of the %d shared buffers the planted lookup added", onIssues, extra)
		}
		for _, run := range []struct {
			which string
			reads planCorpusReads
		}{{"the run that failed", with}, {"the same read again", again}} {
			line := run.reads.most("issues")
			entry := ""
			for _, logged := range log.lines {
				if strings.HasPrefix(logged, planted.name+", "+run.which+", ") {
					entry = logged
				}
			}
			if line == "" || !strings.Contains(entry, line) {
				t.Errorf("the log of %s does not name its node on issues that read most (%q):\n%s", run.which, line, strings.Join(log.lines, "\n"))
			}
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

func (r planCorpusReads) own(relation string) int {
	total := 0
	for _, node := range r.nodes {
		if node.relation == relation {
			total += node.own
		}
	}
	return total
}

func (r planCorpusReads) most(relation string) string {
	line, most := "", -1
	for _, node := range r.nodes {
		if node.relation == relation && node.own > most {
			line, most = node.line, node.own
		}
	}
	return line
}

func requireBM25OwnerIndexes(tb testing.TB, name string, reads planCorpusReads) {
	tb.Helper()
	for _, table := range planCorpusGrowingTables {
		if reads.whole[table] != 0 {
			tb.Errorf("%s reads %s with %d whole-table scans", name, table, reads.whole[table])
		}
		if reads.unkeyed[table] != 0 {
			tb.Errorf("%s reads %s with %d index scans without an index condition", name, table, reads.unkeyed[table])
		}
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
