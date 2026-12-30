//go:build testhooks

package search_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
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
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RPREP", "orrery survey", "")
	apitest.DrainSearchItems(t, ctx, database)
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "orrery", Limit: core.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	read, _ := testserver.Bm25ReadOf(t, database, parameters)
	sent := &storetest.SentStatements{}
	deps.Store = storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1),
		func(config *pgxpool.Config) { config.ConnConfig.DescriptionCacheCapacity = 0 })
	served := testserver.DirectServer(deps)
	const runs = 2
	for run := 1; run <= runs; run++ {
		answer, err := api.ServerRunKeywordSearchForTest(served, core.WithHeldViewer(ctx, parameters.Viewer), parameters, core.SearchStatementBound)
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
	viewer := string(access.VisibilityArgument(parameters.Viewer))
	at := core.SearchBM25ReadParamsForTest(core.SearchSinceForTest)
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
			if words, _ := statement.Text(core.SearchBM25ParamsWordsOfForTest(at) - 1); words != parameters.Text {
				t.Errorf("the read bound %q as its words ($%d), want %q", words, core.SearchBM25ParamsWordsOfForTest(at), parameters.Text)
			}
			sent := 0
			for index := range core.SearchBM25ParamsViewerOfForTest(at) + 1 {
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
	broadened.Text = `"orrery zyzzyva"`
	answer, err := api.ServerRunKeywordSearchForTest(served, core.WithHeldViewer(ctx, broadened.Viewer), broadened, core.SearchStatementBound)
	if err != nil {
		t.Fatalf("search for a phrase that no row holds: %v", err)
	}
	if !answer.Query.Broadened || len(answer.Results) == 0 {
		t.Fatalf("a phrase that no row holds answered %+v, want the results of the broadened read", answer)
	}
	statements := core.SearchParametersStatementsForTest(parameters)
	var texts []string
	for path := range core.SearchBM25PathsForTest {
		texts = append(texts, core.SearchStatementsBm25ReadForTest(statements)[path])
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
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "RLOCK", "orrery survey", "")
	apitest.DrainSearchItems(t, ctx, database)
	const bound = 4 * time.Second
	const tableHeld = bound * 6 / 10
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "orrery", Limit: core.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	sent := &storetest.SentStatements{}
	deps.Store = storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1))
	tx, err := api.ServerBeginKeywordReadForTest(testserver.DirectServer(deps), core.WithHeldViewer(ctx, parameters.Viewer), parameters, bound)
	if err != nil {
		t.Fatalf("begin the keyword read: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	locks, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the locks: %v", err)
	}
	defer func() { _ = locks.Rollback(ctx) }()
	if _, err := locks.Exec(ctx, "reindex index search_items_kind_written_at"); err != nil {
		t.Fatalf("hold the index: %v", err)
	}
	table, err := locks.Begin(ctx)
	if err != nil {
		t.Fatalf("open the savepoint that holds the table: %v", err)
	}
	if _, err := table.Exec(ctx, "lock table search_items in access exclusive mode"); err != nil {
		t.Fatalf("hold the table: %v", err)
	}
	freed := make(chan error, 1)
	started := time.Now()
	time.AfterFunc(tableHeld, func() { freed <- table.Rollback(ctx) })
	_, err = core.ReadBM25ForTest(core.WithHeldViewer(ctx, parameters.Viewer), tx, parameters, bound)
	took := time.Since(started)
	if freeErr := <-freed; freeErr != nil {
		t.Fatalf("free the table: %v", freeErr)
	}
	if !core.SearchStatementEnded(err) {
		t.Fatalf("the read behind the locks ended after %s with %v, want its statement_timeout", took, err)
	}
	if took <= tableHeld || took >= bound+tableHeld/2 {
		t.Errorf("the read behind the locks ended after %s; want one bound of %s, past the table's wait of %s", took, bound, tableHeld)
	}
}

var boundParameter = regexp.MustCompile(`\$[0-9]+`)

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
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	apitest.CreateInteractionIssue(t, handler, "RPLAN", "orrery survey", "")
	apitest.DrainSearchItems(t, ctx, database)
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "orrery", Limit: core.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	read, path := testserver.Bm25ReadOf(t, database, parameters)
	builtin := parameters
	*core.SearchParametersBuiltinForTest(&builtin) = true
	builtinRead, _ := core.SearchParametersBuiltinReadForTest(builtin)
	reads, builtins := &apitest.ReportedPlans{Sent: apitest.SentAs(read)}, &apitest.ReportedPlans{Sent: apitest.SentAs(builtinRead)}
	meanings := &apitest.ReportedPlans{Sent: apitest.SentAs(core.SearchStatementsMeaningEveryForTest(core.SearchParametersStatementsForTest(parameters)))}
	deps.Store = apitest.ExplainedStore(t, ctx, database, func(conn *pgconn.PgConn, notice *pgconn.Notice) {
		reads.Notice(conn, notice)
		builtins.Notice(conn, notice)
		meanings.Notice(conn, notice)
	}, "set plan_cache_mode = force_generic_plan")
	served := testserver.DirectServer(deps)
	requireCustom := func(tb testing.TB, what string, plans []json.RawMessage, want int) {
		tb.Helper()
		if len(plans) != want {
			tb.Errorf("auto_explain reported %d plans of %s, want %d", len(plans), what, want)
		}
		for run, plan := range plans {
			if parameter := boundParameter.FindString(string(plan)); parameter != "" {
				tb.Errorf("run %d of %s went under a generic plan, which keeps %s:\n%.2000s", run+1, what, parameter, plan)
			}
		}
	}
	const runs = 7
	for run := 1; run <= runs; run++ {
		if _, err := api.ServerRunKeywordSearchForTest(served, core.WithHeldViewer(ctx, parameters.Viewer), parameters, core.SearchStatementBound); err != nil {
			t.Fatalf("run %d of the keyword search: %v", run, err)
		}
	}
	requireCustom(t, "the keyword search's read", reads.Take(t), runs)
	for run := 1; run <= runs; run++ {
		if _, err := api.ServerRunKeywordSearchForTest(served, core.WithHeldViewer(ctx, builtin.Viewer), builtin, core.SearchStatementBound); err != nil {
			t.Fatalf("run %d of the built-in keyword search: %v", run, err)
		}
	}
	requireCustom(t, "the built-in read", builtins.Take(t), runs)
	for run := 1; run <= runs; run++ {
		if _, err := api.ServerRunMeaningSearchForTest(served, core.WithHeldViewer(ctx, parameters.Viewer), parameters, core.ReadyEmbeddingForTest(apitest.QueryVector())); err != nil {
			t.Fatalf("run %d of the meaning search: %v", run, err)
		}
	}
	requireCustom(t, "the meaning search's read", reads.Take(t), runs)
	requireCustom(t, "the meaning statement after the read", meanings.Take(t), runs)

	tx, err := deps.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the control's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range core.SearchBM25PlanSettingsForTest {
		if core.SearchBM25PlanSettingsNameForTest(&setting) == "plan_cache_mode" {
			continue
		}
		if _, err := tx.Exec(ctx, "set local "+core.SearchBM25PlanSettingsNameForTest(&setting)+" = "+core.SearchBM25PlanSettingsValueForTest(&setting)); err != nil {
			t.Fatalf("set the control's %s: %v", core.SearchBM25PlanSettingsNameForTest(&setting), err)
		}
	}
	engine, err := core.ReadSearchEngineForTest(ctx, tx, parameters.Text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.Text, err)
	}
	_, names := core.SearchParametersBm25ReadForTest(parameters, path)
	rows, err := tx.Query(ctx, read, core.SearchBM25ReadArgumentsForTest(parameters, engine, names)...)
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
	control := reads.Take(t)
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
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	seedSimpleProtocolCorpus(t, database)
	reserved := testserver.SeedAuthorOnlyComment(t, database, "ALPHA-1", model.Actor{Kind: "user", ID: "alice"}, "periscope")
	apitest.DrainThenAnalyze(t, ctx, database, "vacuum analyze")
	reads := &simpleProtocolReads{}
	served := testserver.DirectServer(deps)
	before := deps
	before.Store = reads.storeOn(t, database)
	old := testserver.DirectServer(before)

	since, until := time.Now().Add(-40*24*time.Hour), time.Now().Add(-10*24*time.Hour)
	texts := []string{"routine", "astrolabe", "routine survey -orrery"}
	filters := []struct {
		name    string
		set     func(*core.SearchParameters)
		meaning bool
	}{
		{"project ALPHA", func(p *core.SearchParameters) { p.Project = "ALPHA" }, false},
		{"project DELTA", func(p *core.SearchParameters) { p.Project = "DELTA" }, false},
		{"projects ALPHA and BRAVO", func(p *core.SearchParameters) { p.Projects = []string{"ALPHA", "BRAVO"} }, false},
		{"status todo", func(p *core.SearchParameters) { p.Status = "todo" }, false},
		{"author bob", func(p *core.SearchParameters) { p.Author = "bob" }, false},
		{"since", func(p *core.SearchParameters) { p.Since = &since }, false},
		{"since and until", func(p *core.SearchParameters) { p.Since, p.Until = &since, &until }, false},
		{"comments alone", func(p *core.SearchParameters) { p.Kinds = core.SearchNoKind &^ (1 << core.SearchCommentKindForTest) }, false},
		{"issues and comments", func(p *core.SearchParameters) {
			p.Kinds = core.SearchNoKind &^ (1<<core.SearchIssueKindForTest | 1<<core.SearchCommentKindForTest)
		}, false},
		{"meaning", func(*core.SearchParameters) {}, true},
		{"meaning, project ALPHA", func(p *core.SearchParameters) { p.Project = "ALPHA" }, true},
		{"built-in", func(p *core.SearchParameters) { *core.SearchParametersBuiltinForTest(p) = true }, false},
		{"no all-kinds index", func(p *core.SearchParameters) {
			*core.SearchParametersMissingIndexesForTest(p) = missingSearchIndex(t, core.SearchBM25IndexForTest)
		}, false},
		{"no count index", func(p *core.SearchParameters) {
			*core.SearchParametersMissingIndexesForTest(p) = missingSearchIndex(t, core.SearchBM25CountIndexForTest)
		}, false},
	}
	type search struct {
		name         string
		parameters   core.SearchParameters
		meaning      bool
		holds, lacks string
	}
	var searches []search
	add := func(name, text string, viewer model.Viewer, set func(*core.SearchParameters), meaning bool) {
		parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: text, Limit: core.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: viewer})
		set(&parameters)
		searches = append(searches, search{name: text + ", " + name, parameters: parameters, meaning: meaning})
	}
	readers := []struct {
		name   string
		viewer model.Viewer
	}{
		{"every project", apitest.EveryProjectViewer},
		{"ALPHA alone", model.Viewer{Person: "bob", Restricted: true, AnyPrivate: true, Sees: []string{"ALPHA"}}},
	}
	for _, reader := range readers {
		for _, text := range texts {
			add("no filter, a reader of "+reader.name, text, reader.viewer, func(*core.SearchParameters) {}, false)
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
		add(more.name, more.text, apitest.EveryProjectViewer, func(p *core.SearchParameters) {
			if more.who.ID != "" {
				p.Who = more.who
			}
		}, false)
		searches[len(searches)-1].holds, searches[len(searches)-1].lacks = more.holds, more.lacks
	}

	answer := func(t *testing.T, served *api.ServerForTest, one search) string {
		t.Helper()
		var response displaymodel.SearchResponse
		var err error
		held := core.WithHeldViewer(ctx, one.parameters.Viewer)
		if one.meaning {
			response, err = api.ServerRunMeaningSearchForTest(served, held, one.parameters, core.ReadyEmbeddingForTest(apitest.QueryVector()))
		} else {
			response, err = api.ServerRunKeywordSearchForTest(served, held, one.parameters, core.SearchStatementBound)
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
		apitest.SeedExec(t, database, step.what, step.statement)
	}
	apitest.DrainThenAnalyze(t, context.Background(), database, "vacuum analyze")
}

type simpleProtocolReads struct {
	reads sync.Map
	sent  atomic.Int64
}

func (r *simpleProtocolReads) watch(parameters core.SearchParameters) {
	statements := core.SearchParametersStatementsForTest(parameters)
	for path := range core.SearchBM25PathsForTest {
		for _, read := range []string{core.SearchStatementsBm25ReadForTest(statements)[path], core.SearchStatementsBm25ReadSeveralForTest(statements)[path], core.SearchStatementsBm25ReadUntilForTest(statements)[path], core.SearchStatementsBm25ReadSeveralUntilForTest(statements)[path]} {
			r.reads.Store(read, true)
		}
	}
	for _, windows := range core.SearchStatementsBuiltinReadForTest(statements) {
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
		asof.Decorate, apitest.PanicOnARefusalAtACut)
	testcleanup.Add(t, pool.Close)
	return &store.Store{Pool: pool}
}

type simpleProtocolReadConn struct {
	store.Conn
	reads *simpleProtocolReads
}

func (c simpleProtocolReadConn) BeginTx(ctx context.Context, options store.BeginOptions) (pgx.Tx, error) {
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

func (tx simpleProtocolReadTx) Begin(ctx context.Context) (pgx.Tx, error) {
	savepoint, err := tx.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return simpleProtocolReadTx{Tx: savepoint, reads: tx.reads}, nil
}

func (tx simpleProtocolReadTx) RollbackAndRelease(ctx context.Context) error {
	return store.RollbackAndRelease(ctx, tx.Tx)
}

func (tx simpleProtocolReadTx) Query(ctx context.Context, sql string, arguments ...any) (pgx.Rows, error) {
	if _, read := tx.reads.reads.Load(sql); !read || sql == "" {
		return tx.Tx.Query(ctx, sql, arguments...)
	}
	tx.reads.sent.Add(1)
	text, err := store.WithLiterals(sql, arguments[1:]...)
	if err != nil {
		return nil, err
	}
	return tx.Tx.Query(ctx, text, pgx.QueryExecModeSimpleProtocol)
}
