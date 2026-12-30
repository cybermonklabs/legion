package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestTheBM25ReadGoesByTheExtendedProtocolWithTheViewerSentOnce runs a keyword search twice on one
// connection and reads what went over the wire. The BM25 read goes as its own text, by the extended
// protocol, with its words and the viewer bound as parameters: the viewer goes once, as one bound
// value, and no statement holds it in its text, where the simple protocol wrote it in every place
// the read names it. The read goes as the unnamed statement in one exchange, so the connection keeps
// no prepared statement of it (pg_prepared_statements holds none), one statement_timeout covers it
// on its first run too, and a connection that keeps no statement descriptions
// (description_cache_capacity=0, as this one) answers a search.
func TestTheBM25ReadGoesByTheExtendedProtocolWithTheViewerSentOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RPREP", "orrery survey", "")
	drainSearchItems(t, ctx, database)
	parameters := searchParameters{text: "orrery", limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	read, _ := bm25ReadOf(t, database, parameters)
	sent := &storetest.SentStatements{}
	deps.Store = storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1),
		func(config *pgxpool.Config) { config.ConnConfig.DescriptionCacheCapacity = 0 })
	served := directServer(deps)
	const runs = 2
	for run := 1; run <= runs; run++ {
		answer, err := served.runKeywordSearch(withHeldViewer(ctx, parameters.viewer), parameters, searchStatementBound)
		if err != nil {
			t.Fatalf("run %d of the search: %v", run, err)
		}
		if !slices.ContainsFunc(answer.Results, func(result displaymodel.SearchResult) bool { return result.ID == issue.Key }) {
			t.Fatalf("run %d of the search answered %+v; want the issue %s", run, answer.Results, issue.Key)
		}
	}
	if blind := sent.Blind(); len(blind) > 0 {
		t.Fatalf("the recorder could not read the wire: %q", blind)
	}
	viewer := string(access.VisibilityArgument(parameters.viewer))
	at := searchBM25ReadParams(searchSince)
	bound := 0
	for _, trip := range sent.RoundTrips() {
		for _, statement := range trip.Statements {
			if strings.Contains(statement.SQL, viewer) {
				t.Errorf("a statement of the search holds the viewer in its text, as the simple protocol writes it: %.200s", statement.SQL)
			}
			if statement.SQL != read {
				continue
			}
			bound++
			if trip.Kind != storetest.RoundTripSync {
				t.Errorf("the read went in a %s round trip, want the extended protocol's (%s)", trip.Kind, storetest.RoundTripSync)
			}
			if words, _ := statement.Text(at.words - 1); words != parameters.text {
				t.Errorf("the read bound %q as its words ($%d), want %q", words, at.words, parameters.text)
			}
			sent := 0
			for index := range at.viewer + 1 {
				if value, ok := statement.Text(index); ok && strings.Contains(value, viewer) {
					sent++
				}
			}
			if sent != 1 {
				t.Errorf("the read sent the viewer in %d of its values, want one", sent)
			}
		}
	}
	if bound != runs {
		t.Fatalf("the read went %d times as its own text with its values bound, want %d", bound, runs)
	}
	broadened := parameters
	broadened.text = `"orrery zyzzyva"`
	answer, err := served.runKeywordSearch(withHeldViewer(ctx, broadened.viewer), broadened, searchStatementBound)
	if err != nil {
		t.Fatalf("search for a phrase that no row holds: %v", err)
	}
	if !answer.Query.Broadened || len(answer.Results) == 0 {
		t.Fatalf("a phrase that no row holds answered %+v, want the results of the broadened read", answer)
	}
	statements := parameters.statements()
	var texts []string
	for path := range searchBM25Paths {
		texts = append(texts, statements.bm25Read[path])
	}
	if !slices.Contains(texts, read) {
		t.Fatal("the read's text is none of the texts looked for among the prepared statements")
	}
	var named int
	if err := deps.Store.Pool.QueryRow(ctx, `select count(*) from pg_prepared_statements where statement = any($1::text[])`, texts).Scan(&named); err != nil {
		t.Fatalf("read the connection's prepared statements: %v", err)
	}
	if named != 0 {
		t.Errorf("the connection keeps %d prepared reads, want none: the read and the broadened read go as the unnamed statement", named)
	}
}

// TestAColdBM25ReadBehindLocksEndsWithinOneBound runs the BM25 read as the first statement of its kind
// on a connection, while another transaction holds search_items for over half of the read's bound and
// then one index of it until the read ends. Parsing the read waits for the table and planning it for
// the index. The read goes in one exchange, so one statement_timeout covers both waits. A read that
// is described first ends the timer between the two, and takes the first wait and then a whole bound.
func TestAColdBM25ReadBehindLocksEndsWithinOneBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "RLOCK", "orrery survey", "")
	drainSearchItems(t, ctx, database)
	const bound = 4 * time.Second
	const tableHeld = bound * 6 / 10
	parameters := searchParameters{text: "orrery", limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	sent := &storetest.SentStatements{}
	deps.Store = storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1))
	tx, err := directServer(deps).beginKeywordRead(withHeldViewer(ctx, parameters.viewer), parameters, bound)
	if err != nil {
		t.Fatalf("begin the keyword read: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	locks, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the locks: %v", err)
	}
	defer func() { _ = locks.Rollback(ctx) }()
	for _, statement := range []string{"reindex index search_items_kind_written_at", "savepoint table_free", "lock table search_items in access exclusive mode"} {
		if _, err := locks.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	freed := make(chan error, 1)
	started := time.Now()
	time.AfterFunc(tableHeld, func() {
		_, err := locks.Exec(ctx, "rollback to savepoint table_free")
		freed <- err
	})
	_, err = readBM25(withHeldViewer(ctx, parameters.viewer), tx, parameters, bound)
	took := time.Since(started)
	if freeErr := <-freed; freeErr != nil {
		t.Fatalf("free the table: %v", freeErr)
	}
	if !searchStatementEnded(err) {
		t.Fatalf("the read behind the locks ended after %s with %v, want its statement_timeout", took, err)
	}
	if took <= tableHeld || took >= bound+tableHeld/2 {
		t.Errorf("the read behind the locks ended after %s; want one bound of %s, past the table's wait of %s", took, bound, tableHeld)
	}
}

// TestTheBM25ReadIsPlannedForItsValuesOnEveryRun runs a keyword search, the same search by the
// built-in read and then a meaning search, seven times each, on one connection whose session keeps
// generic plans (plan_cache_mode = force_generic_plan), as a connection may. auto_explain reports
// the plan of each run: each read is planned for its values, so its plan holds the values and no
// parameter ($n), and the meaning statement after the read keeps the meaning scan's own plan mode.
// The control runs the read without the read's plan_cache_mode, on the same connection: Postgres
// then plans the unnamed statement generically, and the control must fail the check.
func TestTheBM25ReadIsPlannedForItsValuesOnEveryRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := newTestServer(t, testServerOptions{embedder: &fakeEmbedder{}})
	createInteractionIssue(t, handler, "RPLAN", "orrery survey", "")
	drainSearchItems(t, ctx, database)
	parameters := searchParameters{text: "orrery", limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	read, path := bm25ReadOf(t, database, parameters)
	builtin := parameters
	builtin.builtin = true
	builtinRead, _ := builtin.builtinRead()
	reads, builtins := &reportedPlans{sent: sentAs(read)}, &reportedPlans{sent: sentAs(builtinRead)}
	meanings := &reportedPlans{sent: sentAs(parameters.statements().meaningEvery)}
	deps.Store = explainedStore(t, ctx, database, func(conn *pgconn.PgConn, notice *pgconn.Notice) {
		reads.notice(conn, notice)
		builtins.notice(conn, notice)
		meanings.notice(conn, notice)
	}, "set plan_cache_mode = force_generic_plan")
	served := directServer(deps)
	requireCustom := func(tb testing.TB, what string, plans []json.RawMessage, want int) {
		tb.Helper()
		if len(plans) != want {
			tb.Errorf("auto_explain reported %d plans of %s, want %d", len(plans), what, want)
		}
		for run, plan := range plans {
			if parameter := statementParameter.FindString(string(plan)); parameter != "" {
				tb.Errorf("run %d of %s went under a generic plan, which keeps %s:\n%.2000s", run+1, what, parameter, plan)
			}
		}
	}
	const runs = 7
	for run := 1; run <= runs; run++ {
		if _, err := served.runKeywordSearch(withHeldViewer(ctx, parameters.viewer), parameters, searchStatementBound); err != nil {
			t.Fatalf("run %d of the keyword search: %v", run, err)
		}
	}
	requireCustom(t, "the keyword search's read", reads.take(t), runs)
	for run := 1; run <= runs; run++ {
		if _, err := served.runKeywordSearch(withHeldViewer(ctx, builtin.viewer), builtin, searchStatementBound); err != nil {
			t.Fatalf("run %d of the built-in keyword search: %v", run, err)
		}
	}
	requireCustom(t, "the built-in read", builtins.take(t), runs)
	for run := 1; run <= runs; run++ {
		if _, err := served.runMeaningSearch(withHeldViewer(ctx, parameters.viewer), parameters, readyEmbedding(queryVector())); err != nil {
			t.Fatalf("run %d of the meaning search: %v", run, err)
		}
	}
	requireCustom(t, "the meaning search's read", reads.take(t), runs)
	requireCustom(t, "the meaning statement after the read", meanings.take(t), runs)

	tx, err := deps.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the control's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range searchBM25PlanSettings {
		if setting.name == "plan_cache_mode" {
			continue
		}
		if _, err := tx.Exec(ctx, "set local "+setting.name+" = "+setting.value); err != nil {
			t.Fatalf("set the control's %s: %v", setting.name, err)
		}
	}
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.text, err)
	}
	_, names := parameters.bm25Read(path)
	rows, err := tx.Query(ctx, read, searchBM25ReadArguments(parameters, engine, names)...)
	if err != nil {
		t.Fatalf("run the control: %v", err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("run the control: %v", err)
	}
	if _, err := tx.Exec(ctx, "select 1"); err != nil {
		t.Fatalf("end the control's portal: %v", err)
	}
	control := reads.take(t)
	plan := json.RawMessage(`null`)
	if len(control) > 0 {
		plan = control[0]
	}
	explaintest.RequireControlFails(t, "the read run without its plan_cache_mode", "the control",
		"a read planned for its values from one under a generic plan", plan, func(tb testing.TB) {
			requireCustom(tb, "the control", control, 1)
		})
}

// TestASearchAnswersAsWhenItsReadWentByTheSimpleProtocol runs each search twice over one corpus:
// once as the server runs it, and once with the BM25 read sent by pgx's simple protocol, as the
// server sent it before, with each value written into the read's text. The two answers are the
// same, every member of the response compared: the results and their order, the total, what is
// reachable and whether the total is capped. Three texts (a common word, a rare word, three words
// of which one is excluded) take each filter in turn: a project, a small project (the narrow read),
// several projects, a status, an author, a start, a start and an end, one kind, two kinds, the
// meaning search, the built-in read and a missing index; each for a reader of every project and for
// a restricted reader who may read one project. Three searches more: a phrase that no row holds,
// which the broadened read answers, and a comment reserved for its author, searched by its author,
// who gets it, and by another person, who does not.
func TestASearchAnswersAsWhenItsReadWentByTheSimpleProtocol(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, database, deps := newTestServer(t, testServerOptions{embedder: &fakeEmbedder{}})
	seedSimpleProtocolCorpus(t, database)
	reserved := seedAuthorOnlyComment(t, database, "ALPHA-1", model.Actor{Kind: "user", ID: "alice"}, "periscope")
	drainThenAnalyze(t, ctx, database, "vacuum analyze")
	reads := &simpleProtocolReads{}
	served := directServer(deps)
	before := deps
	before.Store = reads.storeOn(t, database)
	old := directServer(before)

	since, until := time.Now().Add(-40*24*time.Hour), time.Now().Add(-10*24*time.Hour)
	texts := []string{"routine", "astrolabe", "routine survey -orrery"}
	filters := []struct {
		name    string
		set     func(*searchParameters)
		meaning bool
	}{
		{"project ALPHA", func(p *searchParameters) { p.project = "ALPHA" }, false},
		{"project DELTA", func(p *searchParameters) { p.project = "DELTA" }, false},
		{"projects ALPHA and BRAVO", func(p *searchParameters) { p.projects = []string{"ALPHA", "BRAVO"} }, false},
		{"status todo", func(p *searchParameters) { p.status = "todo" }, false},
		{"author bob", func(p *searchParameters) { p.author = "bob" }, false},
		{"since", func(p *searchParameters) { p.since = &since }, false},
		{"since and until", func(p *searchParameters) { p.since, p.until = &since, &until }, false},
		{"comments alone", func(p *searchParameters) { p.kinds = searchNoKind &^ (1 << searchCommentKind) }, false},
		{"issues and comments", func(p *searchParameters) { p.kinds = searchNoKind &^ (1<<searchIssueKind | 1<<searchCommentKind) }, false},
		{"meaning", func(*searchParameters) {}, true},
		{"meaning, project ALPHA", func(p *searchParameters) { p.project = "ALPHA" }, true},
		{"built-in", func(p *searchParameters) { p.builtin = true }, false},
		{"no all-kinds index", func(p *searchParameters) { p.missingIndexes = missingSearchIndex(t, searchBM25Index) }, false},
		{"no count index", func(p *searchParameters) { p.missingIndexes = missingSearchIndex(t, searchBM25CountIndex) }, false},
	}
	type search struct {
		name         string
		parameters   searchParameters
		meaning      bool
		holds, lacks string
	}
	var searches []search
	add := func(name, text string, viewer model.Viewer, set func(*searchParameters), meaning bool) {
		parameters := searchParameters{text: text, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: viewer}
		set(&parameters)
		searches = append(searches, search{name: text + ", " + name, parameters: parameters, meaning: meaning})
	}
	readers := []struct {
		name   string
		viewer model.Viewer
	}{
		{"every project", everyProjectViewer},
		{"ALPHA alone", model.Viewer{Person: "bob", Restricted: true, AnyPrivate: true, Sees: []string{"ALPHA"}}},
	}
	for _, reader := range readers {
		for _, text := range texts {
			add("no filter, a reader of "+reader.name, text, reader.viewer, func(*searchParameters) {}, false)
		}
		for i, filter := range filters {
			add(filter.name+", a reader of "+reader.name, texts[i%len(texts)], reader.viewer, filter.set, filter.meaning)
		}
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	for _, more := range []struct {
		name, text   string
		who          model.Actor
		holds, lacks string
	}{
		{name: "a phrase that no row holds", text: `"routine zyzzyva"`, holds: `"broadened":true`},
		{name: "a comment reserved for its author, asked by the author", text: "periscope", holds: reserved},
		{name: "a comment reserved for its author, asked by another", text: "periscope", who: bob, lacks: reserved},
	} {
		add(more.name, more.text, everyProjectViewer, func(p *searchParameters) {
			if more.who.ID != "" {
				p.who = more.who
			}
		}, false)
		searches[len(searches)-1].holds, searches[len(searches)-1].lacks = more.holds, more.lacks
	}

	answer := func(t *testing.T, served *server, one search) string {
		t.Helper()
		var response displaymodel.SearchResponse
		var err error
		held := withHeldViewer(ctx, one.parameters.viewer)
		if one.meaning {
			response, err = served.runMeaningSearch(held, one.parameters, readyEmbedding(queryVector()))
		} else {
			response, err = served.runKeywordSearch(held, one.parameters, searchStatementBound)
		}
		if err != nil {
			return "error: " + err.Error()
		}
		response.TookMS, response.SearchID = 0, ""
		encoded, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("%s: encode the answer: %v", one.name, err)
		}
		return string(encoded)
	}
	whole, answered := sha256.New(), 0
	for _, one := range searches {
		reads.watch(one.parameters)
		was := reads.sent.Load()
		got, want := answer(t, served, one), answer(t, old, one)
		if reads.sent.Load() == was {
			t.Fatalf("%s: the search before sent no read by the simple protocol, so the comparison compares nothing", one.name)
		}
		if got != want {
			t.Errorf("%s answers\n%s\nwant, as when its read went by the simple protocol,\n%s", one.name, got, want)
		}
		if one.holds != "" && !strings.Contains(got, one.holds) {
			t.Errorf("%s answers\n%s\nwant it to hold %s", one.name, got, one.holds)
		}
		if one.lacks != "" && strings.Contains(got, one.lacks) {
			t.Errorf("%s answers\n%s\nwant it to hold no %s", one.name, got, one.lacks)
		}
		if !strings.HasPrefix(got, "error: ") && !strings.Contains(got, `"results":[]`) {
			answered++
		}
		fmt.Fprintln(whole, got)
	}
	if answered < len(searches)/2 {
		t.Errorf("%d of %d searches answered a result, want most, so the comparison compares answers", answered, len(searches))
	}
	t.Logf("%d searches, %d with results, %d reads by the simple protocol; the answers' sha256 %x", len(searches), answered, reads.sent.Load(), whole.Sum(nil))
}

func missingSearchIndex(t testing.TB, name string) store.SearchIndexSet {
	t.Helper()
	at := slices.IndexFunc(store.SearchIndexes(), func(index store.SearchIndex) bool { return index.Name == name })
	if at < 0 {
		t.Fatalf("store.SearchIndexes holds no %s", name)
	}
	return store.SearchIndexSet(1) << at
}

func seedSimpleProtocolCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	const words = `(array['routine', 'survey', 'orrery', 'sextant', 'ledger', 'harbor', 'quarry', 'lantern'])`
	text := func(n string) string {
		return `(select string_agg(` + words + `[1 + (` + n + ` * w * 7 + w * w) % 8], ' ') from generate_series(1, 2 + ` + n + ` % 9) w)`
	}
	sized := `(values ('ALPHA', 40), ('BRAVO', 40), ('CHARLIE', 20), ('DELTA', 2)) p(key, size) cross join lateral generate_series(1, p.size) n`
	author := `jsonb_build_object('kind', 'user', 'id', case when n % 3 = 0 then 'bob' else 'alice' end)`
	for _, step := range []struct{ what, statement string }{
		{"the projects", `insert into projects (key, name, default_assignee)
			values ('ALPHA', 'Alpha', 'alice'), ('BRAVO', 'Bravo', 'alice'), ('CHARLIE', 'Charlie', 'alice'), ('DELTA', 'Delta', 'alice')`},
		{"the issues", `insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
			select p.key || '-' || n, p.key, n, initcap(` + text("n") + `) || case when n % 13 = 0 then ' Astrolabe' else '' end,
			       (array['triage', 'todo', 'done'])[1 + n % 3], ` + author + `,
			       'R' || lpad(n::text, 6, '0'), now() - (n * 2 || ' days')::interval, now() - (n || ' days')::interval from ` + sized},
		{"the comments", `insert into comments (issue_key, author, body, created_at)
			select key, created_by, ` + text("number + 1") + `, updated_at from issues`},
		{"the asks", `insert into asks (issue_key, author, question, created_at)
			select key, created_by, ` + text("number + 2") + `, updated_at from issues`},
		{"the messages", `insert into messages (issue_key, author, body, created_at)
			select key, created_by, ` + text("number + 3") + `, updated_at from issues`},
		{"the documents", `insert into artifacts (project_key, slug, name, kind, created_by, created_at)
			select p.key, 'sheet-' || n, initcap(` + text("n + 4") + `) || '.md', 'doc', ` + author + `, now() - (n || ' days')::interval from ` + sized},
		{"the documents' text", `insert into artifact_versions (artifact_id, number, markdown, authors)
			select id, 1, ` + text("length(slug)") + ` || chr(10), '[]' from artifacts where slug like 'sheet-%'`},
	} {
		seedExec(t, database, step.what, step.statement)
	}
	drainThenAnalyze(t, context.Background(), database, "vacuum analyze")
}

type simpleProtocolReads struct {
	reads sync.Map
	sent  atomic.Int64
}

func (r *simpleProtocolReads) watch(parameters searchParameters) {
	statements := parameters.statements()
	for path := range searchBM25Paths {
		for _, read := range []string{statements.bm25Read[path], statements.bm25ReadSeveral[path], statements.bm25ReadUntil[path], statements.bm25ReadSeveralUntil[path]} {
			r.reads.Store(read, true)
		}
	}
	for _, windows := range statements.builtinRead {
		for _, read := range windows {
			r.reads.Store(read, true)
		}
	}
}

func (r *simpleProtocolReads) storeOn(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	opened, err := pgxpool.NewWithConfig(context.Background(), database.Pool.Config())
	if err != nil {
		t.Fatalf("open a pool that sends the read by the simple protocol: %v", err)
	}
	pool := store.NewPool(opened, func(next store.Conn) store.Conn { return simpleProtocolReadConn{Conn: next, reads: r} },
		asof.Decorate, panicOnARefusalAtACut)
	testcleanup.Add(t, pool.Close)
	return &store.Store{Pool: pool}
}

type simpleProtocolReadConn struct {
	store.Conn
	reads *simpleProtocolReads
}

func (c simpleProtocolReadConn) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return simpleProtocolReadTx{Tx: tx, reads: c.reads}, nil
}

type simpleProtocolReadTx struct {
	pgx.Tx
	reads *simpleProtocolReads
}

func (tx simpleProtocolReadTx) Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error) {
	if _, read := tx.reads.reads.Load(sql); !read || sql == "" {
		return tx.Tx.Query(ctx, sql, arguments...)
	}
	tx.reads.sent.Add(1)
	values := slices.Clone(arguments)
	values[0] = pgx.QueryExecModeSimpleProtocol
	return tx.Tx.Query(ctx, sql, values...)
}
