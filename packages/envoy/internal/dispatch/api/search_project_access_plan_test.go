package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// planCorpusGrowingTables are the tables of the plan corpus that grow with the data: a statement
// may read them through an index alone, where the same statement without its access tests does.
var planCorpusGrowingTables = []string{
	"issues", "artifacts", "artifact_versions", "document_search", "embeddings", "asks", "comments",
	"messages", "events", "search_text_versions", "graph_nodes", "graph_tuples", "search_items",
}

// seedPlanCorpus grows the project access fixture to a corpus of a few thousand rows of each table
// that grows with the data, over its projects - OPEN, VAULT where the fixture holds it, THIRD and
// FOURTH: 600 issues of each with a comment, an ask and a message each, 600 documents of each with
// a version, a vector for each of them, and the events and keyword versions each post's history
// reads at a cut. A statement's natural plan, priced as the planner prices production's tables, is
// what is compared, since on the handful of rows of a fixture every plan
// costs about the same. Autovacuum is off on its tables and the seed ends in one VACUUM ANALYZE,
// so the statistics and the visibility map every read of the check plans against are the ones the
// seed left, whatever else the test binary runs beside it: an autovacuum or auto-analyze landing
// between two reads of one statement changed which plan the second took.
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
	drainSearchItems(t, t.Context(), f.database)
	seedExec(t, f.database, "vacuum and analyze the plan corpus", "vacuum analyze")
}

// planCorpusStatement is one statement the plan check reads, with the arguments its caller binds.
type planCorpusStatement struct {
	name, sql string
	arguments []any
	present   *searchParameters
}

// planCorpusStatements is every statement search, the related-item check and the cross-project
// question read, in each scope, at the present and at a cut, bound for viewer as their callers bind
// them for a search of projectAccessWord: of OPEN alone where they name one project, of the
// projects severalProjects lists where they name several, and of every project where they name
// none.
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
		arguments := searchQueryArguments(parameters)
		if meaning {
			arguments = searchMeaningQueryArguments(parameters, queryVector(), identity)
		}
		statement := planCorpusStatement{name: name, sql: sql, arguments: arguments}
		if present {
			statement.present = &parameters
		}
		return statement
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
		return planCorpusStatement{name: name, sql: sql, arguments: append(arguments, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer))}
	}
	cut := func(sql string) string {
		bound, err := asof.Bind(sql, asof.CutAt(versions.Cut))
		if err != nil {
			t.Fatalf("bind a statement to the cut: %v", err)
		}
		return bound
	}
	list := []planCorpusStatement{
		search("keyword", statements.keyword, nil, false, true),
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
		{name: "relatedOtherProjects", sql: relatedOtherProjectsSQL, arguments: relatedOtherProjectsArguments(queryVector(), "OPEN", identity, viewer)},
	}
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

// planCorpusReads is what one measured pipeline read: per-table scan buffers and whole scans,
// and the pipeline's total shared buffers. Present searches retain their page-only measurements
// too, so candidate work cannot dilute the existing page guard.
type planCorpusReads struct {
	table   map[string]int
	whole   map[string]int
	buffers int
	plan    []byte
	page    *planCorpusReads
}

// writePlan keeps a failing check's EXPLAIN JSON where CI retains undeclared test outputs.
func (reads planCorpusReads) writePlan(t *testing.T, statement, role, mode, which string) {
	t.Helper()
	directory := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if directory == "" {
		return
	}
	name := strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' ||
			r == '.' || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, statement+"-"+role+"-"+mode+"-"+which+".json")
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, reads.plan, 0o600); err != nil {
		t.Errorf("write EXPLAIN JSON %s: %v", path, err)
		return
	}
	t.Logf("EXPLAIN JSON: %s", path)
}

// readPlanCorpusStatement measures the real present-search pipeline in one snapshot: a literal
// BM25 read and then the generic/custom prepared page. Candidate preparation returns real arrays
// under this transaction's role/viewer/mode. Its exact renderer is also explained once for buffer
// attribution; the preparatory execution is not counted a second time. Only the candidate phase
// uses production's BM25 planner settings, which readBM25 resets before the natural page.
func readPlanCorpusStatement(t *testing.T, connection *pgxpool.Conn, requests *store.Store, viewer model.Viewer, name string, statement planCorpusStatement, sql, mode string) planCorpusReads {
	t.Helper()
	ctx := store.WithViewer(context.Background(), viewer)
	options := pgx.TxOptions{}
	if statement.present != nil {
		options.IsoLevel = pgx.RepeatableRead
	}
	tx, err := requests.Pool.BeginTx(ctx, options)
	if err != nil {
		t.Fatalf("begin the read of %s: %v", name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range append(append([]string{}, searchMeaningScan...), "set local jit = off", "set local plan_cache_mode = force_"+mode+"_plan") {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	arguments := statement.arguments
	var candidates, count []byte
	if statement.present != nil {
		var role string
		if err := tx.QueryRow(ctx, `select current_setting('role')`).Scan(&role); err != nil {
			t.Fatal(err)
		}
		setLocalRole(t, tx, "none")
		if _, err := tx.Exec(ctx, bm25PlanFunction); err != nil {
			t.Fatalf("install %s's typed BM25 body reader: %v", name, err)
		}
		setLocalRole(t, tx, role)
		read, err := readBM25(ctx, tx, *statement.present, SearchStatementBound)
		if err != nil {
			t.Fatalf("prepare %s's real BM25 candidates under %s/%s: %v", name, role, mode, err)
		}
		if len(read.ids) == 0 {
			t.Fatalf("%s prepared no BM25 candidates, so its page probes would be vacuous", name)
		}
		arguments = searchBM25StatementArguments(arguments, read)
		if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
			t.Fatal(err)
		}
		candidates = planCorpusBM25Body(t, ctx, tx, *statement.present, read.engine, false)
		if _, err := tx.Exec(ctx, searchBM25ReadPlanReset); err != nil {
			t.Fatal(err)
		}
		count = planCorpusBM25Body(t, ctx, tx, *statement.present, read.engine, true)
	}
	types, literals := statementLiterals(t, connection, sql, arguments)
	if _, err := tx.Exec(ctx, "prepare plan_corpus_read("+strings.Join(types, ", ")+") as "+sql); err != nil {
		t.Fatalf("prepare %s: %v", name, err)
	}
	// A prepared statement belongs to the connection, not the transaction.
	defer func() { _, _ = tx.Exec(ctx, "deallocate plan_corpus_read") }()
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) execute plan_corpus_read("+strings.Join(literals, ", ")+")").Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v", name, err)
	}
	page := planCorpusReadJSON(t, name, raw)
	if statement.present == nil {
		return page
	}
	// The page root already charges every buffer its opaque count/keyed functions read. Add
	// the exact count body's per-table attribution, but never add its root total again.
	countReads := planCorpusReadJSON(t, name+" count body", count)
	for _, table := range planCorpusGrowingTables {
		page.table[table] += countReads.table[table]
		page.whole[table] += countReads.whole[table]
	}
	candidateReads := planCorpusReadJSON(t, name+" candidate body", candidates)
	reads := planCorpusReads{table: map[string]int{}, whole: map[string]int{},
		buffers: candidateReads.buffers + page.buffers, page: &page}
	for _, table := range planCorpusGrowingTables {
		reads.table[table] = candidateReads.table[table] + page.table[table]
		reads.whole[table] = candidateReads.whole[table] + page.whole[table]
	}
	reads.plan, err = json.Marshal(struct {
		Candidates json.RawMessage `json:"candidates"`
		Count      json.RawMessage `json:"count_attribution"`
		Page       json.RawMessage `json:"page"`
	}{candidates, count, raw})
	if err != nil {
		t.Fatal(err)
	}
	return reads
}

func planCorpusBM25Body(t *testing.T, ctx context.Context, tx pgx.Tx, parameters searchParameters, engine searchEngine, countOnly bool) []byte {
	t.Helper()
	window := searchSince
	if parameters.until != nil {
		window = searchUntil
	}
	p := searchBM25ReadParams(window)
	statement := `select pg_temp.bm25_plan(` + searchBM25Inputs(parameters.projectScope(),
		parameters.kinds.candidateKinds(), p, searchBM25NameQuery(p)) + fmt.Sprintf(`, %t, true)`, countOnly)
	var raw []byte
	if err := tx.QueryRow(ctx, statement, searchBM25ReadArguments(parameters, engine)...).Scan(&raw); err != nil {
		t.Fatalf("explain the exact BM25 body (count=%t): %v", countOnly, err)
	}
	return raw
}

func planCorpusReadJSON(t *testing.T, name string, raw []byte) planCorpusReads {
	t.Helper()
	var plans []struct {
		Plan planCorpusNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the plan of %s: %v", name, err)
	}
	reads := planCorpusReads{table: map[string]int{}, whole: map[string]int{}, buffers: plans[0].Plan.SharedHit + plans[0].Plan.SharedRead, plan: raw}
	var walk func(node planCorpusNode)
	walk = func(node planCorpusNode) {
		own := node.SharedHit + node.SharedRead
		for _, child := range node.Plans {
			own -= child.SharedHit + child.SharedRead
			walk(child)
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
	walk(plans[0].Plan)
	return reads
}

// planCorpusNode is the part of an EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) node the plan check
// reads.
type planCorpusNode struct {
	NodeType   string           `json:"Node Type"`
	Relation   string           `json:"Relation Name"`
	SharedHit  int              `json:"Shared Hit Blocks"`
	SharedRead int              `json:"Shared Read Blocks"`
	Plans      []planCorpusNode `json:"Plans"`
}

// TestTheProjectAccessTestsKeepEachStatementsPlan: on a corpus of a few thousand rows of each table
// that grows with the data (seedPlanCorpus), each statement search, the related-item check and the
// cross-project question read (planCorpusStatements) reads, as the owner and the request role,
// in its natural generic and custom page plans, beside the literal BM25 read of a present search,
// what the same pipeline reads with each of
// its access tests made true (searchAccessTestMarker), for a reader who may read every project: of
// each growing table, and of the whole statement, no more than a quarter more shared buffers than
// it, beside a margin of 64 for the tests' own reads. A plan may read a table another way than the
// statement without the tests reads it, provided it does not read more of it. Written as a coalesce
// or a case, an access test is priced as passing half the rows, which can make the planner trade
// owner reads by primary key for whole reads of issues, artifacts and embeddings.
// Under the request role, neither plan may read a growing table whole more times than the plan
// without its access tests.
// Page planning disables no method; only the BM25 phase uses production's required scan settings.
// It warms both forms before measuring each role and plan mode: the first run after either
// changes pays first-call costs that are not the access tests' cost.
// A failing statement check writes every EXPLAIN JSON plan it read to TEST_UNDECLARED_OUTPUTS_DIR when set.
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
	ownerRequests := storetest.RequestAsOwner(t, f.database)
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
			var plans [2][2][4][]byte
			for roleIndex, requests := range []*store.Store{ownerRequests, f.served.deps.Store} {
				role := "owner"
				if roleIndex != 0 {
					role = "request"
				}
				for modeIndex, mode := range []string{"generic", "custom"} {
					readPlanCorpusStatement(t, connection, requests, viewer, statement.name, statement, statement.sql, mode)
					readPlanCorpusStatement(t, connection, requests, viewer, statement.name+" without its access tests", statement, without, mode)
					with := readPlanCorpusStatement(t, connection, requests, viewer, statement.name, statement, statement.sql, mode)
					bare := readPlanCorpusStatement(t, connection, requests, viewer, statement.name+" without its access tests", statement, without, mode)
					restrictedReads := readPlanCorpusStatement(t, connection, requests, restricted, statement.name+" for bob", bob, bob.sql, mode)
					readableReads := readPlanCorpusStatement(t, connection, requests, viewer, statement.name+" narrowed to bob's projects", readable, readable.sql, mode)
					plans[roleIndex][modeIndex] = [4][]byte{with.plan, bare.plan, restrictedReads.plan, readableReads.plan}
					requirePlanCorpusBounds(t, statement.name, role+" "+mode, role == "request",
						[4]planCorpusReads{with, bare, restrictedReads, readableReads})
					if with.page != nil {
						// Preserve the original page-only guard too: shared candidate work must
						// not dilute a page regression inside the combined pipeline's bound.
						requirePlanCorpusBounds(t, statement.name, role+" "+mode+" page", role == "request",
							[4]planCorpusReads{*with.page, *bare.page, *restrictedReads.page, *readableReads.page})
					}
				}
			}
			if t.Failed() {
				for roleIndex, role := range []string{"owner", "request"} {
					for modeIndex, mode := range []string{"generic", "custom"} {
						for planIndex, which := range []string{"with-access", "without-access", "bob", "narrowed"} {
							planCorpusReads{plan: plans[roleIndex][modeIndex][planIndex]}.writePlan(t, statement.name, role, mode, which)
						}
					}
				}
			}
		})
	}
}

func requirePlanCorpusBounds(t *testing.T, name, label string, request bool, reads [4]planCorpusReads) {
	t.Helper()
	with, bare, restrictedReads, readableReads := reads[0], reads[1], reads[2], reads[3]
	for _, table := range planCorpusGrowingTables {
		if request && with.whole[table] > bare.whole[table] {
			t.Errorf("%s, %s plan: reads %s whole %d times, and %d without its access tests",
				name, label, table, with.whole[table], bare.whole[table])
		}
		if with.table[table] > bare.table[table]*5/4+64 {
			t.Errorf("%s, %s plan: reads %d shared buffers of %s (%d scans of it whole), and %d (%d) without its access tests",
				name, label, with.table[table], table, with.whole[table], bare.table[table], bare.whole[table])
		}
	}
	if with.buffers > bare.buffers*5/4+64 {
		t.Errorf("%s, %s plan: reads %d shared buffers, and %d without its access tests", name, label, with.buffers, bare.buffers)
	}
	if restrictedReads.buffers > readableReads.buffers*5/4+64 {
		t.Errorf("%s, %s plan: reads %d shared buffers for bob, and %d for the reader of every project narrowed to bob's projects",
			name, label, restrictedReads.buffers, readableReads.buffers)
	}
	t.Logf("%s, %s plan: %d shared buffers, %d without its access tests, %d for bob, %d narrowed to bob's projects; whole scans %v, %v without",
		name, label, with.buffers, bare.buffers, restrictedReads.buffers, readableReads.buffers, with.whole, bare.whole)
}
