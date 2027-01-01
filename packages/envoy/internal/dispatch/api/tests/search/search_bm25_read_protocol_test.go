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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// TestTheBM25ReadGoesByTheExtendedProtocolWithTheViewerSentOnce runs a keyword search twice for each
// of three readers on one connection and reads what went over the wire. The BM25 read goes as its own
// text, by the extended protocol, with its words, the reader's credential and the viewer bound as
// parameters: the viewer goes once, as one bound value, and no statement holds it in its text, where
// the simple protocol wrote it in every place the read names it. A caller who proves no author binds
// a null credential. Each run parses and executes the read in one round trip and parses it in no
// other, so one statement_timeout covers it on its first run too. The read goes as the unnamed
// statement, so the connection keeps no prepared statement of it (pg_prepared_statements holds none),
// and a connection that keeps no statement descriptions (description_cache_capacity=0, as this one)
// answers a search.
func TestTheBM25ReadGoesByTheExtendedProtocolWithTheViewerSentOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RPREP", "orrery survey", "")
	apitest.DrainSearchItems(t, ctx, database)
	sent := &storetest.SentStatements{}
	deps.Store = storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1),
		func(config *pgxpool.Config) { config.ConnConfig.DescriptionCacheCapacity = 0 })
	served := testserver.DirectServer(deps)
	at := searchkit.SearchBM25ReadParamsForTest(searchkit.SearchSinceForTest)
	alice := model.Actor{Kind: "user", ID: "alice"}
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Limit: searchkit.SearchDefaultLimitForTest, Who: alice, Viewer: apitest.EveryProjectViewer})
	read, _ := testserver.Bm25ReadOf(t, database, parameters)
	const runs = 2
	for _, reader := range []struct {
		name   string
		who    model.Actor
		viewer model.Viewer
		proved bool
	}{
		{"a reader of every project", alice, apitest.EveryProjectViewer, true},
		{"a restricted reader", alice, model.Viewer{Person: "alice", Restricted: true, AnyPrivate: true, Sees: []string{"RPREP"}}, true},
		{"a caller who proves no author", model.Actor{Kind: "session", ID: "unproved"}, apitest.EveryProjectViewer, false},
	} {
		asked := parameters
		asked.Who, asked.Viewer = reader.who, reader.viewer
		text, _ := testserver.Bm25ReadOf(t, database, asked)
		credential, proved := graphstore.ActingCredentialBytes(reader.who)
		if proved != reader.proved {
			t.Fatalf("%s: proves an author: %t, want %t", reader.name, proved, reader.proved)
		}
		viewer := string(access.VisibilityArgument(reader.viewer))
		before := len(sent.RoundTrips())
		for run := 1; run <= runs; run++ {
			answer, err := api.ServerRunKeywordSearchForTest(served, core.WithHeldViewer(ctx, reader.viewer), asked, searchkit.SearchStatementBound)
			if err != nil {
				t.Fatalf("%s: run %d of the search: %v", reader.name, run, err)
			}
			if !slices.ContainsFunc(answer.Results, func(result displaymodel.SearchResult) bool { return result.ID == issue.Key }) {
				t.Fatalf("%s: run %d of the search answered %+v; want the issue %s", reader.name, run, answer.Results, issue.Key)
			}
		}
		parsed, bound := 0, 0
		for _, trip := range sent.RoundTrips()[before:] {
			parses := slices.Contains(trip.Prepared, text)
			if parses {
				parsed++
			}
			for _, statement := range trip.Statements {
				if strings.Contains(statement.SQL, viewer) {
					t.Errorf("%s: a statement of the search holds the viewer in its text, as the simple protocol writes it: %.200s", reader.name, statement.SQL)
				}
				if statement.SQL != text {
					continue
				}
				bound++
				if trip.Kind != storetest.RoundTripSync || !parses {
					t.Errorf("%s: the read was executed in a %s round trip that parses it: %t; want one %s round trip for both", reader.name, trip.Kind, parses, storetest.RoundTripSync)
				}
				if words, _ := statement.Text(searchkit.SearchBM25ParamsWordsOfForTest(at) - 1); words != asked.Text {
					t.Errorf("%s: the read bound %q as its words ($%d), want %q", reader.name, words, searchkit.SearchBM25ParamsWordsOfForTest(at), asked.Text)
				}
				if got, set := statement.Text(searchkit.SearchBM25ParamsSeenOfForTest(at) - 1); set != proved || got != string(credential) {
					t.Errorf("%s: the read bound %q (set: %t) as its credential ($%d), want %q (set: %t)", reader.name, got, set, searchkit.SearchBM25ParamsSeenOfForTest(at), credential, proved)
				}
				if got, _ := statement.Text(searchkit.SearchBM25ParamsViewerOfForTest(at) - 1); got != viewer {
					t.Errorf("%s: the read bound %q as its viewer ($%d), want %q", reader.name, got, searchkit.SearchBM25ParamsViewerOfForTest(at), viewer)
				}
				times := 0
				for index := range searchkit.SearchBM25ParamsViewerOfForTest(at) + 1 {
					if value, ok := statement.Text(index); ok && strings.Contains(value, viewer) {
						times++
					}
				}
				if times != 1 {
					t.Errorf("%s: the read sent the viewer in %d of its values, want one", reader.name, times)
				}
			}
		}
		if bound != runs || parsed != runs {
			t.Fatalf("%s: the read was executed %d times and parsed in %d round trips, want %d of each", reader.name, bound, parsed, runs)
		}
	}
	if blind := sent.Blind(); len(blind) > 0 {
		t.Fatalf("the recorder could not read the wire: %q", blind)
	}
	broadened := parameters
	broadened.Text = `"orrery zyzzyva"`
	answer, err := api.ServerRunKeywordSearchForTest(served, core.WithHeldViewer(ctx, broadened.Viewer), broadened, searchkit.SearchStatementBound)
	if err != nil {
		t.Fatalf("search for a phrase that no row holds: %v", err)
	}
	if !answer.Query.Broadened || len(answer.Results) == 0 {
		t.Fatalf("a phrase that no row holds answered %+v, want the results of the broadened read", answer)
	}
	statements := searchkit.SearchParametersStatementsForTest(parameters)
	var texts []string
	for path := range searchkit.SearchBM25PathsForTest {
		texts = append(texts, searchkit.SearchStatementsBm25ReadForTest(statements)[path])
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
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Limit: searchkit.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	read, path := testserver.Bm25ReadOf(t, database, parameters)
	builtin := parameters
	*searchkit.SearchParametersBuiltinForTest(&builtin) = true
	builtinRead, _ := searchkit.SearchParametersBuiltinReadForTest(builtin)
	reads, builtins := &apitest.ReportedPlans{Sent: apitest.SentAs(read)}, &apitest.ReportedPlans{Sent: apitest.SentAs(builtinRead)}
	meanings := &apitest.ReportedPlans{Sent: apitest.SentAs(searchkit.SearchStatementsMeaningEveryForTest(searchkit.SearchParametersStatementsForTest(parameters)))}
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
		if _, err := api.ServerRunKeywordSearchForTest(served, core.WithHeldViewer(ctx, parameters.Viewer), parameters, searchkit.SearchStatementBound); err != nil {
			t.Fatalf("run %d of the keyword search: %v", run, err)
		}
	}
	requireCustom(t, "the keyword search's read", reads.Take(t), runs)
	for run := 1; run <= runs; run++ {
		if _, err := api.ServerRunKeywordSearchForTest(served, core.WithHeldViewer(ctx, builtin.Viewer), builtin, searchkit.SearchStatementBound); err != nil {
			t.Fatalf("run %d of the built-in keyword search: %v", run, err)
		}
	}
	requireCustom(t, "the built-in read", builtins.Take(t), runs)
	for run := 1; run <= runs; run++ {
		if _, err := api.ServerRunMeaningSearchForTest(served, core.WithHeldViewer(ctx, parameters.Viewer), parameters, searchkit.ReadyEmbeddingForTest(apitest.QueryVector())); err != nil {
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
	for _, setting := range searchkit.SearchBM25PlanSettingsForTest {
		if searchkit.SearchBM25PlanSettingsNameForTest(&setting) == "plan_cache_mode" {
			continue
		}
		if _, err := tx.Exec(ctx, "set local "+searchkit.SearchBM25PlanSettingsNameForTest(&setting)+" = "+searchkit.SearchBM25PlanSettingsValueForTest(&setting)); err != nil {
			t.Fatalf("set the control's %s: %v", searchkit.SearchBM25PlanSettingsNameForTest(&setting), err)
		}
	}
	engine, err := searchkit.ReadSearchEngineForTest(ctx, tx, parameters.Text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.Text, err)
	}
	_, names := searchkit.SearchParametersBm25ReadForTest(parameters, path)
	rows, err := tx.Query(ctx, read, searchkit.SearchBM25ReadArgumentsForTest(parameters, engine, names)...)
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
		set     func(*searchkit.SearchParameters)
		meaning bool
	}{
		{"project ALPHA", func(p *searchkit.SearchParameters) { p.Project = "ALPHA" }, false},
		{"project DELTA", func(p *searchkit.SearchParameters) { p.Project = "DELTA" }, false},
		{"projects ALPHA and BRAVO", func(p *searchkit.SearchParameters) { p.Projects = []string{"ALPHA", "BRAVO"} }, false},
		{"status todo", func(p *searchkit.SearchParameters) { p.Status = "todo" }, false},
		{"author bob", func(p *searchkit.SearchParameters) { p.Author = "bob" }, false},
		{"since", func(p *searchkit.SearchParameters) { p.Since = &since }, false},
		{"since and until", func(p *searchkit.SearchParameters) { p.Since, p.Until = &since, &until }, false},
		{"comments alone", func(p *searchkit.SearchParameters) {
			p.Kinds = searchkit.SearchNoKind &^ (1 << searchkit.SearchCommentKindForTest)
		}, false},
		{"issues and comments", func(p *searchkit.SearchParameters) {
			p.Kinds = searchkit.SearchNoKind &^ (1<<searchkit.SearchIssueKindForTest | 1<<searchkit.SearchCommentKindForTest)
		}, false},
		{"meaning", func(*searchkit.SearchParameters) {}, true},
		{"meaning, project ALPHA", func(p *searchkit.SearchParameters) { p.Project = "ALPHA" }, true},
		{"built-in", func(p *searchkit.SearchParameters) { *searchkit.SearchParametersBuiltinForTest(p) = true }, false},
		{"no all-kinds index", func(p *searchkit.SearchParameters) {
			*searchkit.SearchParametersMissingIndexesForTest(p) = missingSearchIndex(t, searchkit.SearchBM25IndexForTest)
		}, false},
		{"no count index", func(p *searchkit.SearchParameters) {
			*searchkit.SearchParametersMissingIndexesForTest(p) = missingSearchIndex(t, searchkit.SearchBM25CountIndexForTest)
		}, false},
	}
	type search struct {
		name         string
		parameters   searchkit.SearchParameters
		meaning      bool
		holds, lacks string
	}
	var searches []search
	add := func(name, text string, viewer model.Viewer, set func(*searchkit.SearchParameters), meaning bool) {
		parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: text, Limit: searchkit.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: viewer})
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
			add("no filter, a reader of "+reader.name, text, reader.viewer, func(*searchkit.SearchParameters) {}, false)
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
		add(more.name, more.text, apitest.EveryProjectViewer, func(p *searchkit.SearchParameters) {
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
			page, ran := api.ServerRunMeaningSearchForTest(served, held, one.parameters, searchkit.ReadyEmbeddingForTest(apitest.QueryVector()))
			response, err = page.SearchResponse, ran
		} else {
			page, ran := api.ServerRunKeywordSearchForTest(served, held, one.parameters, searchkit.SearchStatementBound)
			response, err = page.SearchResponse, ran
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
	sent atomic.Int64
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
	if len(arguments) == 0 || arguments[0] != pgx.QueryExecModeExec {
		return tx.Tx.Query(ctx, sql, arguments...)
	}
	tx.reads.sent.Add(1)
	text, err := store.WithLiterals(sql, arguments[1:]...)
	if err != nil {
		return nil, err
	}
	return tx.Tx.Query(ctx, text, pgx.QueryExecModeSimpleProtocol)
}
