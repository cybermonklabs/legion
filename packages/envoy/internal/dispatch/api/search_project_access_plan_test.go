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

// planCorpusGrowingTables are the tables of the plan corpus that grow with the data: a statement
// may read them through an index alone, where the same statement without its access tests does.
var planCorpusGrowingTables = []string{
	"issues", "artifacts", "artifact_versions", "document_search", "embeddings", "asks", "comments",
	"messages", "events", "search_text_versions", "graph_nodes", "graph_tuples",
}

// seedPlanCorpus grows the project access fixture to a corpus of a few thousand rows of each table
// that grows with the data, over its projects - OPEN, VAULT where the fixture holds it, THIRD and
// FOURTH: 600 issues of each with a comment, an ask and a message each, 600 documents of each with
// a version, a vector for each of them, and the events and keyword versions each post's history
// reads at a cut. Each project's partition of meaning_vectors holds the copies of its vectors, under
// a graph of its own, as the index pass builds them (graphs), for the vector forms of the meaning
// statements to read: at about 1,200 windows a partition, their natural plans read it by bitmap
// scans, which the planner prices below a walk of the graph at that size
// (TestTheVectorArmsWalkTheirProjectsGraph holds the walk itself). A statement's natural plan,
// priced as the planner prices production's tables, is what is compared, since on the handful of
// rows of a fixture every plan costs about the same.
// Autovacuum is off on its tables and on each partition, as storetest.Open's template turns it off
// on search_items, and the seed ends in one VACUUM ANALYZE once search_items holds the corpus
// (drainThenAnalyze), so the statistics and the visibility map every read of the check plans
// against are the ones the seed left, whatever else the test binary runs beside it: an autovacuum
// or auto-analyze landing between two reads of one statement can change which plan the second
// takes.
func seedPlanCorpus(t *testing.T, f projectAccessFixture) {
	t.Helper()
	for _, table := range append([]string{"projects", "people"}, planCorpusGrowingTables...) {
		seedExec(t, f.database, "hold "+table+"'s statistics still",
			"alter table "+table+" set (autovacuum_enabled = false, toast.autovacuum_enabled = false)")
	}
	// The fixture's crowd (seedVaultWalkCrowd) is a hundred and one copies of one vector under keys
	// no issue holds, which TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead walks against.
	// Copies of one vector are a degenerate HNSW graph, whose random levels decide from one build
	// to the next how far a walk reaches before it comes back short, so the corpus holds no copy.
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
	// Each window's vector is its own: a similarity to the query of 0.05 to 0.138 on dimension
	// one, the rest on an axis of its own, numbered by the row. Windows of one vector apiece make a
	// degenerate HNSW graph, whose random levels decide from one build to the next how far a walk
	// reaches before it comes back short, and so whether a read sorts its kind a second time.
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
				       ('[' || z.similarity::text || ',' || repeat('0,', z.axis - 2)
				            || sqrt(1 - z.similarity * z.similarity)::text || repeat(',0', $2 - z.axis) || ']')::vector,
				       now(), array['b1']
				  from (select r.*, (3 + n % ($2 - 3))::int as axis, 0.05 + (n % 89) / 1000.0 as similarity
				          from (select source.*, row_number() over (order by source.id) as n from (`+rows+`) source) r) z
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
	graphs(t, f.database)
	seedExec(t, f.database, "hold the meaning vector partitions' statistics still", `do $$
		declare partition regclass;
		begin
			for partition in select h.inhrelid::regclass from pg_inherits h where h.inhparent = 'public.meaning_vectors'::regclass loop
				execute format('alter table %s set (autovacuum_enabled = false, toast.autovacuum_enabled = false)', partition);
			end loop;
		end $$`)
	drainThenAnalyze(t, t.Context(), f.database, "vacuum analyze")
}

// planCorpusStatement is one statement the plan check reads, with the arguments its caller binds
// and the settings its caller's transaction adds to searchMeaningScan's (scan). accessTestsOf
// names the statement of the list that holds the access tests of the rows this one is bound with:
// the related-item check's statements read their keyword rows from the arguments its match
// answered, so those rows' access tests are the match's (relatedKeywordMatches).
type planCorpusStatement struct {
	name, sql     string
	arguments     []any
	bm25Read      bool
	scan          []string
	accessTestsOf string
}

// planCorpusStatements is every statement search, the related-item check and the cross-project
// question read, in each scope, at the present and at a cut, bound for viewer as their callers bind
// them for a search of projectAccessWord: of OPEN alone where they name one project, of the
// projects severalProjects lists where they name several, and of every project where they name
// none. The present's seven meaning forms (searchMeaningForms.forms) are read twice, each over the
// scope it is written for: as written, and in their vector form (searchStatements.vectors, named
// with planCorpusVectorsSuffix), which runMeaningSearch runs where its arms reach a searched
// project, bound with the projects its arms walk as it binds them: each project the search reads
// (meaningVectorReadProjects) whose partition has a graph, walked by both arms, and, for a search of
// every project, the comment arm's read of the comments of no project.
func planCorpusStatements(t *testing.T, f projectAccessFixture, viewer model.Viewer, severalProjects []string) []planCorpusStatement {
	t.Helper()
	identity := f.served.deps.Embedder.Identity()
	statements := searchKinds(0).statements()
	var graphed []string
	if err := f.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(p.key order by p.key), '{}') from projects p
		where to_regclass('public.' || meaning_vectors_partition_name(p.key) || '_hnsw') is not null`).Scan(&graphed); err != nil {
		t.Fatalf("read the projects whose partitions have a graph: %v", err)
	}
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
		switch {
		case present:
			arguments = withMeaningVectorChoiceWhere(t, t.Context(), f.database, parameters, meaning,
				presentSearchArguments(t, t.Context(), f.database, parameters, arguments))
		case meaning:
			// A meaning statement at a cut binds its vector arms' reach after its own arguments.
			arguments = withMeaningVectorChoice(t, t.Context(), f.database, parameters, arguments)
		}
		return planCorpusStatement{name: name, sql: sql, arguments: arguments}
	}
	// reach is what the vector forms' arms reach for a search of scope, as runMeaningSearch binds
	// it: each project the search reads (meaningVectorReadProjects) whose partition has a graph,
	// walked by both arms, and the comments of no project for a search that names no project.
	reach := func(name string, scope func(*searchParameters)) (searchParameters, meaningVectorReach) {
		parameters := searchParameters{text: projectAccessWord, limit: searchDefaultLimit, who: who, viewer: viewer}
		if scope != nil {
			scope(&parameters)
		}
		var walked []string
		read := meaningVectorReadProjects(parameters)
		if read == nil {
			read = graphed
		}
		for _, project := range read {
			if slices.Contains(graphed, project) {
				walked = append(walked, project)
			}
		}
		if len(walked) == 0 {
			t.Fatalf("%s walks no graph of the projects with one, %v, so its arms read nothing", name, graphed)
		}
		return parameters, meaningVectorReach{walked: map[int][]string{searchDocumentKind: walked, searchCommentKind: walked},
			noProject: meaningVectorReadsNoProject(parameters)}
	}
	// A vector form binds the reach of the arms every statement holds and its own arms' reach as one
	// (meaningVectorReach.with), as runMeaningSearch binds them.
	vectors := func(name, sql string, scope func(*searchParameters)) planCorpusStatement {
		parameters, reached := reach(name+planCorpusVectorsSuffix, scope)
		return planCorpusStatement{name: name + planCorpusVectorsSuffix, sql: sql,
			arguments: presentVectorFormArguments(t, t.Context(), f.database, parameters, queryVector(), identity, reached)}
	}
	// split is the vector form sql cut in two (searchMeaningSplit), as a search whose arms run
	// beside its keyword read sends it: the arms' statement bound as runMeaningSearch binds it
	// (searchMeaningSplit.armsArguments), and the page statement bound to the vector form's
	// arguments and the answer the arms' statement gives on the corpus.
	split := func(name, sql string, scope func(*searchParameters)) []planCorpusStatement {
		cut, held := statements.splits[sql]
		if !held {
			t.Fatalf("the vector form %s has no split", name)
		}
		parameters, reached := reach(name, scope)
		arms := planCorpusStatement{name: name + planCorpusArmsSuffix, sql: cut.arms,
			arguments: cut.armsArguments(searchMeaningQueryArguments(t.Context(), parameters, queryVector(), identity), reached)}
		page := vectors(name, sql, scope)
		page.name, page.sql = name+planCorpusPageSuffix, cut.page
		page.arguments = append(page.arguments, planCorpusArmsAnswer(t, f, arms)...)
		return []planCorpusStatement{arms, page}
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
	// count is a capped count (countBM25), bound to the read's values, in a transaction that holds
	// what its search's does when it runs: the read's plan settings set back, and the count's own
	// settings (searchParameters.countScan).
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
	// The related-item check's match (relatedKeywordMatchesQuery) reads search_items for its
	// statements, which are bound with the rows it answered for this viewer: the access tests of
	// the keyword legs are the match's, which the list reads as a statement of its own, one for
	// each project the check's statements are bound for.
	terms := relatedTerms{Terms: []relatedTerm{{Lexeme: projectAccessWord, IDF: 2.5}}, TSQuery: "'" + projectAccessWord + "'"}
	matchName := map[string]string{"OPEN": "relatedKeywordMatches", "": "relatedKeywordMatchesEvery"}
	match := func(project string) planCorpusStatement {
		return planCorpusStatement{name: matchName[project], sql: relatedKeywordMatchesQuery, arguments: relatedMatchArguments(project, viewer, terms)}
	}
	related := func(name, sql, project string, meaning, excluding bool) planCorpusStatement {
		arguments := []any{terms.TSQuery, project, suggestionSearchDepth, projectAccessWord, headlineOptions, 0, contracts.SearchKindDepth, searchFusionK}
		if meaning {
			arguments = append(arguments, embed.Literal(queryVector()), searchMeaningFloor, identity)
		}
		arguments = append(arguments, relatedMatchesOver(t, f.database, project, viewer, terms).arguments()...)
		if excluding {
			arguments = append(arguments, []string{"OPEN-1"})
		}
		arguments = append(arguments, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer))
		arguments = appendSearchOrigins(t.Context(), arguments, false)
		if meaning {
			arguments = withMeaningVectorChoice(t, t.Context(), f.database, searchParameters{project: project, viewer: viewer}, arguments)
		}
		return planCorpusStatement{name: name, sql: sql, arguments: arguments, accessTestsOf: matchName[project]}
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
	)
	scope := func(form searchMeaningForm) func(*searchParameters) {
		switch {
		case form.scope == meaningEveryProject:
			return nil
		case form.projects == searchSeveralProjects && form.window == searchUntil:
			return severalUntil
		case form.projects == searchSeveralProjects:
			return several
		case form.window == searchUntil:
			return until
		}
		return one
	}
	for _, form := range statements.forms() {
		list = append(list, search(form.name, *form.text, scope(form), true, true))
	}
	for _, form := range statements.vectors.forms() {
		list = append(list, vectors(form.name, *form.text, scope(form)))
		list = append(list, split(form.name, *form.text, scope(form))...)
	}
	list = append(list,
		match("OPEN"),
		match(""),
		related("relatedKeyword", relatedKeywordQuery, "OPEN", false, false),
		related("relatedKeywordExcluding", relatedKeywordExcludingQuery, "OPEN", false, true),
		related("relatedMeaning", relatedMeaningQuery, "", true, false),
		related("relatedMeaningScoped", relatedMeaningScopedQuery, "OPEN", true, false),
		related("relatedMeaningJoined", relatedMeaningJoinedQuery, "OPEN", true, false),
		related("relatedMeaningExcluding", relatedMeaningExcludingQuery, "", true, true),
		related("relatedMeaningScopedExcluding", relatedMeaningScopedExcludingQuery, "OPEN", true, true),
		related("relatedMeaningJoinedExcluding", relatedMeaningJoinedExcludingQuery, "OPEN", true, true),
		planCorpusStatement{name: "relatedOtherProjects", sql: relatedOtherProjectsSQL, arguments: relatedOtherProjectsArguments(
			testRelatedOtherProjectsReach(t, t.Context(), f.database, "OPEN", viewer, -1), queryVector(), "OPEN", identity, viewer)},
	)
	for _, ranked := range []bool{false, true} {
		suffix, filter := "Whole", whole
		if ranked {
			suffix, filter = "Ranked", nil
		}
		list = append(list,
			search("pastKeyword"+suffix, cut(searchAsOfQuery(versions, ranked, 0)), filter, false, false),
			search("pastMeaning"+suffix, cut(searchAsOfMeaningQuery(versions, ranked, 0, false, true)), filter, true, false),
			search("pastMeaningScoped"+suffix, cut(searchAsOfMeaningScopedQuery(versions, ranked, 0, false)), func(p *searchParameters) {
				one(p)
				if filter != nil {
					filter(p)
				}
			}, true, false),
		)
	}
	return list
}

// planCorpusVectorsSuffix names the vector form of a meaning statement among planCorpusStatements,
// and planCorpusArmsSuffix and planCorpusPageSuffix the two statements it is cut into for a search
// whose arms run beside its keyword read (searchMeaningSplit).
const (
	planCorpusVectorsSuffix = "Vectors"
	planCorpusArmsSuffix    = "Vectors arms"
	planCorpusPageSuffix    = "Vectors page"
)

// readsVectorArms is whether the plan check's statement name is one whose plan runs the vector arms
// and so must read a partition of meaning_vectors and never the graph of every project's vectors:
// a vector form whole, or its arms' statement.
func readsVectorArms(name string) bool {
	return strings.HasSuffix(name, planCorpusVectorsSuffix) || strings.HasSuffix(name, planCorpusArmsSuffix)
}

// planCorpusArmsAnswer is what the page statement binds after the vector form's arguments: the
// answer arms, an arms' statement, gives on the corpus, read as runMeaningArms reads it
// (meaningArmsAnswer.scanTargets, pageArguments), in a REPEATABLE READ transaction under the
// meaning scan's settings.
func planCorpusArmsAnswer(t *testing.T, f projectAccessFixture, arms planCorpusStatement) []any {
	t.Helper()
	ctx := t.Context()
	tx, err := f.database.Pool.BeginTx(ctx, presentSearchTx)
	if err != nil {
		t.Fatalf("begin the read of %s: %v", arms.name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, strings.Join(searchScanSettings(searchMeaningScan, searchStatementBound), "; ")); err != nil {
		t.Fatalf("set the settings of %s: %v", arms.name, err)
	}
	answer := newMeaningArmsAnswer()
	if err := tx.QueryRow(ctx, arms.sql, arms.arguments...).Scan(answer.scanTargets()...); err != nil {
		t.Fatalf("read the answer of %s: %v", arms.name, err)
	}
	return answer.pageArguments()
}

// meaningVectorSharedGraph is the HNSW index of every project's vectors of every kind
// (embeddings_cosine), which no vector form may read: a walk of it lets rows outside a reader's
// access steer which readable rows the reader finds (INFRA-6722's R5). The issue, ask and message
// arms walk their own kinds' graphs, embeddings_cosine_<kind>, which are not this index.
const meaningVectorSharedGraph = "embeddings_cosine"

// readsIndex answers the line of the first node of r that reads index, and whether one does,
// executed or not: a node the plan holds but did not run reads it under other arguments.
func (r planCorpusReads) readsIndex(index string) (string, bool) {
	for _, node := range r.nodes {
		if node.index == index {
			return node.line, true
		}
	}
	return "", false
}

// planCorpusReads is what one natural plan read: the shared buffers each growing table's scans
// read (a scan's own, less its children's), how many of those scans read the table whole, the
// shared buffers the whole statement read, and each node of the plan with the shared buffers it
// read itself (nodes), which a failed bound logs (logPlanCorpusReads).
type planCorpusReads struct {
	table   map[string]int
	whole   map[string]int
	unkeyed map[string]int
	buffers int
	nodes   []planCorpusNodeRead
}

// planCorpusNodeRead is one node of a plan read: the line logPlanCorpusReads logs for it, the
// relation it reads, if any, and the shared buffers it read itself, less its children's.
type planCorpusNodeRead struct {
	line, relation, index string
	own                   int
}

// readPlanCorpusStatement runs statement under EXPLAIN (ANALYZE, BUFFERS) on connection, on the
// settings every meaning statement runs on (searchMeaningScan) with JIT off and the ones its
// caller's transaction adds (statement.scan), and answers what it read. A search statement runs
// prepared, in its generic plan or its custom one (mode), with no planner method turned off. A
// BM25 read runs unprepared with its arguments, under the read's own plan settings
// (searchBM25ReadPlanSettings, in its scan), which turn sequential scans, bitmap scans and sorts
// off; mode changes nothing there.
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
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, timing off, format json) "+run, arguments...).Scan(&raw); err != nil {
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
		reads.nodes = append(reads.nodes, planCorpusNodeRead{relation: node.Relation, index: node.Index, own: own,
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

// planCorpusNode is the part of an EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) node the plan check
// reads.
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
// names the node and relation that took the buffers and whether a second run reads them too.
//
// The vector forms of the present's meaning statements (planCorpusVectorsSuffix) are held to the
// same bounds, and each of their plans must read a partition of meaning_vectors, which the test
// logs with the nodes that read one and their shared buffers (partitionReads), so a form whose arms
// read nothing cannot pass for one whose arms keep their plan. So is each vector form cut in two for
// a search whose arms run beside its keyword read (searchMeaningSplit): its arms' statement
// (planCorpusArmsSuffix), which must read a partition too, and its page statement
// (planCorpusPageSuffix), bound to the answer the arms' statement gives on the corpus.
//
// Three controls cover the check: the whole statement's bound alone must fail at 817 shared
// buffers against 595; an unindexed lookup of issues planted in the one-project BM25 read must fail
// the bound, with each run's log naming its node on issues that read most; and the same lookup
// planted in the document arm's walk of the one-project vector form and of its arms' statement,
// run for each window the walk reads, and in its page statement's read of each row of the document
// arm's answer, must fail the bound too.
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
	checked := planCorpusStatements(t, f, viewer, named)
	byName := map[string]planCorpusStatement{}
	for _, statement := range checked {
		byName[statement.name] = statement
	}
	for _, statement := range checked {
		t.Run(statement.name, func(t *testing.T) {
			t.Parallel()
			// Use one session for all comparisons of this statement. Other subtests only read
			// the corpus; none changes the catalogs, planner statistics, or visibility map.
			connection, err := f.database.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatalf("acquire a connection for %s: %v", statement.name, err)
			}
			defer connection.Release()
			// A statement bound with the rows another statement of the list read binds that
			// statement's access tests (accessTestsOf), which the list reads beside themselves.
			holder, listed := byName[statement.accessTestsOf]
			if !strings.Contains(statement.sql, searchAccessTestMarker) &&
				(!listed || !strings.Contains(holder.sql, searchAccessTestMarker)) {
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
				if readsVectorArms(statement.name) {
					nodes, buffers := with.partitionReads()
					if nodes == 0 {
						t.Errorf("%s, %s plan reads no partition of meaning_vectors, so its vector arms read nothing", statement.name, mode)
					}
					t.Logf("%s, %s plan: %d nodes read partitions of meaning_vectors, %d shared buffers of their own", statement.name, mode, nodes, buffers)
					for _, reads := range []planCorpusReads{with, restrictedReads} {
						if line, walks := reads.readsIndex(meaningVectorSharedGraph); walks {
							t.Errorf("%s, %s plan reads %s, the graph of every project's vectors: %s", statement.name, mode, meaningVectorSharedGraph, strings.TrimSpace(line))
						}
					}
				}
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
	// The control, on the wide path: the one-project read with an unindexed lookup added to its
	// owner filter, which the indexed-owner check must reject.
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
	// The control of the vector forms: the same unindexed lookup of issues, planted in the document
	// arm's walk of the one-project vector form, where it runs for each window the walk reads, must
	// fail the bound against that form without its access tests; and so must the same lookup planted
	// in the walk of that form's arms' statement. The page statement reads the arms' answer as bound
	// rows, and the same lookup of issues planted in its read of the document rows passed the bound on
	// this corpus (21,303 shared buffers against 22,093 without the access tests), so its control
	// plants an unindexed read of events, a growing table the page reads none of, in its bound gate.
	for _, suffix := range []string{planCorpusVectorsSuffix, planCorpusArmsSuffix, planCorpusPageSuffix} {
		t.Run("meaningScoped"+suffix+" with an unindexed lookup planted in its arms", func(t *testing.T) {
			i := slices.IndexFunc(checked, func(statement planCorpusStatement) bool {
				return statement.name == "meaningScoped"+suffix
			})
			if i < 0 {
				t.Fatalf("the plan check reads no meaningScoped%s", suffix)
			}
			scoped := checked[i]
			planted := scoped
			planted.name += " with an unindexed lookup planted in its arms"
			if suffix == planCorpusPageSuffix {
				t.Logf("%s binds the arms' answer: the gate %v, %d bytes of document rows and %d of comment rows", scoped.name,
					scoped.arguments[len(scoped.arguments)-3], len(scoped.arguments[len(scoped.arguments)-2].(string)), len(scoped.arguments[len(scoped.arguments)-1].(string)))
				gate := "\n),\nmeaning_document as ("
				if held := strings.Count(scoped.sql, gate); held != 1 {
					t.Fatalf("%s holds the end of its bound gate %d times, want 1", scoped.name, held)
				}
				planted.sql = strings.Replace(scoped.sql, gate,
					"\n   where not exists (select from events plan_vector_control where plan_vector_control.payload::text = 'plan control' offset 0)"+gate, 1)
			} else {
				live := "a.kind = 'doc' and " + meaningVectorTestNeutral("a.project_key = v.project_key")
				if held := strings.Count(scoped.sql, live); held != 2 {
					t.Fatalf("%s holds the document arm's owner test %d times, want 2: its walk's and its exact read's", scoped.name, held)
				}
				planted.sql = inVectorWalk(t, scoped.sql, "document", live,
					"not exists (select from issues plan_vector_control where plan_vector_control.title = a.name offset 0) and "+live)
			}
			with := readPlanCorpusStatement(t, connection, planted.name, planted, planted.sql, "custom")
			bare := readPlanCorpusStatement(t, connection, scoped.name+" without its access tests", scoped,
				strings.ReplaceAll(scoped.sql, searchAccessTestMarker+"(", searchAccessTestMarker+"(true or "), "custom")
			if nodes, _ := with.partitionReads(); readsVectorArms(scoped.name) && nodes == 0 {
				t.Errorf("the control's plan reads no partition of meaning_vectors, so its lookup ran on no window the arm read")
			}
			if !requirePlanCorpusAccessBound(&planCorpusLog{TB: t}, planted.name, "custom", with, bare) {
				t.Errorf("the control passed the bound: %d shared buffers, %d of them of issues and %d of events, and %d, %d and %d without the access tests and the lookup",
					with.buffers, with.table["issues"], with.table["events"], bare.buffers, bare.table["issues"], bare.table["events"])
			}
			t.Logf("%s, custom plan: %d shared buffers, %d of issues, %d of events; %d, %d and %d without its access tests and the lookup",
				planted.name, with.buffers, with.table["issues"], with.table["events"], bare.buffers, bare.table["issues"], bare.table["events"])
		})
	}
	// The control of the whole statement's bound alone, with the reads run 49608349533 took of
	// pastKeywordWhole's custom plan: 817 shared buffers against 595, with no growing table over
	// its own bound. The bound must answer that it failed, which is what logs the reads' nodes.
	t.Run("the whole statement's bound alone, as run 49608349533 read pastKeywordWhole", func(t *testing.T) {
		log := &planCorpusLog{TB: t}
		if !requirePlanCorpusAccessBound(log, "pastKeywordWhole", "custom", planCorpusReads{buffers: 817}, planCorpusReads{buffers: 595}) {
			t.Errorf("the bound passed 817 shared buffers against 595 without the access tests, so such a read logs no node")
		}
		if len(log.lines) != 1 || !strings.Contains(log.lines[0], "reads 817 shared buffers, and 595 without its access tests") {
			t.Errorf("the bound wrote %q, want the whole statement's failure alone", log.lines)
		}
	})
	// The control of the bound's log, on the wide path: the same unindexed lookup, read against the
	// one-project read without its access tests, must fail the bound, the plan's reads of issues
	// must hold most of the buffers it reads beyond the read without it, and the log of the failure
	// must name the node on issues that read most, in the run that failed and in the same read run
	// again.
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
	// The shared-graph check where the corpus cannot hide it: with sorts priced off (enable_sort =
	// off), the planner takes any index that gives a read's order over a sort, so the every-project
	// vector form's plan reads embeddings_cosine wherever one of its reads is ordered so that index
	// can serve it, whatever this corpus's sizes make a sort cost. That graph is retired
	// (store.RetiredIndexes), so no database a test opens holds it: the check builds it again, as a
	// rollback's rebuild does, last, after every other check of this test has read its plans. Its
	// control is the same form with the read of the comments of no project ordered by the bare
	// distance, which must read embeddings_cosine, as the walk that index gives left out windows on
	// TestAHiddenRowChangesNoReadersMeaningResults's fixture.
	t.Run("the shared-graph check with sorts priced off, and its control the no-project read's exact order taken away", func(t *testing.T) {
		rebuildRetiredIndexes(t, f.database)
		var every planCorpusStatement
		for _, statement := range checked {
			if statement.name == "meaningEvery"+planCorpusVectorsSuffix {
				every = statement
			}
		}
		if every.sql == "" {
			t.Fatal("no meaningEveryVectors statement in the corpus")
		}
		exactOrder := "order by (e.embedding <=> $9::vector) + 0\n   " + searchWindowLimit
		planted := inNoProjectRead(t, every.sql, &meaningVectorCommentArm, exactOrder, "order by e.embedding <=> $9::vector\n   "+searchWindowLimit)
		sortsOff := every
		sortsOff.scan = append(slices.Clone(every.scan), "set local enable_sort = off")
		for _, mode := range []string{"generic", "custom"} {
			if line, walks := readPlanCorpusStatement(t, connection, every.name+" with sorts priced off", sortsOff, every.sql, mode).readsIndex(meaningVectorSharedGraph); walks {
				t.Errorf("with sorts priced off the %s plan of meaningEveryVectors reads %s, the graph of every project's vectors: %s", mode, meaningVectorSharedGraph, strings.TrimSpace(line))
			}
			if _, walks := readPlanCorpusStatement(t, connection, every.name+" with the bare order and sorts priced off", sortsOff, planted, mode).readsIndex(meaningVectorSharedGraph); !walks {
				t.Errorf("control: with the bare order and sorts priced off the %s plan of meaningEveryVectors reads no %s, so this check cannot see a read that walks it", mode, meaningVectorSharedGraph)
			}
		}
	})
}

// planCorpusLog is a testing.TB that keeps what the bound and its log write, for the control of
// the log, in place of failing the test.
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

// logPlanCorpusReads logs, for a read that failed a bound, each node of its plan with the shared
// buffers it read itself (planCorpusReads.nodes), beside the same read run again at once (again).
// A buffer the plan reads on every run shows in both, at the node that reads it; one that only the
// failing run read shows only in the first.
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

// own is the shared buffers the plan's nodes on relation read themselves.
func (r planCorpusReads) own(relation string) int {
	total := 0
	for _, node := range r.nodes {
		if node.relation == relation {
			total += node.own
		}
	}
	return total
}

// most is the logged line of the plan's node on relation that read the most shared buffers
// itself, or "" where no node reads relation.
func (r planCorpusReads) most(relation string) string {
	line, most := "", -1
	for _, node := range r.nodes {
		if node.relation == relation && node.own > most {
			line, most = node.line, node.own
		}
	}
	return line
}

// partitionReads is how many nodes of the plan read a partition of meaning_vectors, as a vector
// arm does, and the shared buffers those nodes read themselves.
func (r planCorpusReads) partitionReads() (nodes, buffers int) {
	for _, node := range r.nodes {
		if strings.HasPrefix(node.relation, "meaning_vectors_p_") {
			nodes++
			buffers += node.own
		}
	}
	return nodes, buffers
}

// requireBM25OwnerIndexes fails tb where the BM25 read reads a growing table whole or through an
// index with no condition: each live owner probe must use its key rather than scan the table for
// every candidate.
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

// requirePlanCorpusAccessBound fails tb where with, the statement with its access tests, reads
// more than a quarter more shared buffers than bare, without them, beside 64, of a growing table
// or in all, and answers whether it failed.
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
