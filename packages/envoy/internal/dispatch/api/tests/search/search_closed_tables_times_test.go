//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestClosedSearchTablesTimes is a measurement for the design of INFRA-8556's closed search tables, and no check: it
// runs only where DISPATCH_BENCH_DATABASE_URL names a disposable corpus database (cmd/dispatch-seed).
//
// It makes a full member and a restricted member of the smallest project, makes one other project private, and runs
// each form of search once as each of them through the API on the system pool, recording every statement. Each
// statement that names a search table is then run again, in a transaction of the search's kind with the settings the
// server sent, in these arms:
//
//	owner         as the tables' owner: today's search (phase 1)
//	app-open      as dispatch_app with the reader's viewer, the search tables without row security (phase 1): the
//	              move of the routes to the request pool alone
//	ruled-owner   as the owner with the reader's viewer, search_items and meaning_vectors read through views that hold
//	              the rule as a plain condition (phase 1): the speed of owner-run functions that apply the rule
//	app-policy    as dispatch_app with the reader's viewer, row security and a policy of the rule on each search table
//	              (phase 2): the third design
//	open-policy   as dispatch_open under the same policies (phase 2, full member only): rules off on the request pool
//
// For the restricted member's statements it also compares the rows of the owner's run with those of a run under the
// policies with the server's own project filter taken out, and with those of the same run without the policies, which
// must differ somewhere: that control shows the comparison can fail.
func TestClosedSearchTablesTimes(t *testing.T) {
	databaseURL := os.Getenv("DISPATCH_BENCH_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DISPATCH_BENCH_DATABASE_URL must point at a disposable corpus database")
	}
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open corpus database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate corpus database: %v", err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	bench := &closedBench{t: t, database: database, runs: closedBenchRuns()}
	bench.logCorpus()

	recorder := &closedTablesRecorder{settings: map[*pgx.Conn][]string{}}
	traced := storetest.TracedStore(t, database, recorder)
	broker := events.NewBroker()
	tokens := ciphertokentest.NewStubBroker(t)
	handler, deps := newClosedTablesHandler(t, traced, corpusQueryEmbedder(t, database), broker, tokens)
	bench.prepareReaders(deps)
	bench.caller = testserver.NewBrokerCaller(t)
	agentToken := apitest.PersonScopedTokenAnswer(bench.caller.Jkt)
	agentToken.Person, agentToken.Session = closedBenchFull, closedBenchSession
	tokens.Says(closedBenchToken, agentToken)
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/search?q=reads&keywords_only=true", nil, closedBenchFull); response.Code != http.StatusOK {
		t.Fatalf("the search that drains the queue: status=%d", response.Code)
	}
	if _, err := database.Pool.Exec(ctx, "analyze"); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	bench.installPolicies()

	queries := corpusReadsQueries(t, database)
	var captured []closedRequest
	for _, reader := range []closedReader{bench.full, bench.limited, bench.agent} {
		for _, form := range bench.forms(queries) {
			if form.fullOnly && reader.name == "limited" {
				continue
			}
			recorder.reset()
			request := apitest.NewDispatchRequest(t, http.MethodGet, form.target, nil, reader.login)
			if reader.name == "agent" {
				request = bench.caller.Presenting(t, http.MethodGet, form.target, closedBenchToken, nil)
			}
			for name, value := range form.headers {
				request.Header.Set(name, value)
			}
			response := httptest.NewRecorder()
			started := time.Now()
			handler.ServeHTTP(response, request)
			took := time.Since(started)
			var body struct {
				Degraded string `json:"degraded"`
				Results  []struct {
					Kind string `json:"kind"`
					ID   string `json:"id"`
				} `json:"results"`
				Total int `json:"total"`
			}
			_ = json.Unmarshal(response.Body.Bytes(), &body)
			statements := recorder.take()
			for _, fault := range recorder.takeFaults() {
				t.Logf("SERVERFAULT reader=%s form=%s error=%q", reader.name, form.name, fault)
			}
			kept := closedSearchStatements(statements)
			t.Logf("REQUEST reader=%s form=%s status=%d route_ms=%.1f results=%d total=%d degraded=%q statements=%d search_table_statements=%d",
				reader.name, form.name, response.Code, ms(took), len(body.Results), body.Total, body.Degraded, len(statements), len(kept))
			if response.Code != http.StatusOK {
				t.Logf("MISSING reader=%s form=%s status=%d body=%.300s", reader.name, form.name, response.Code, response.Body.String())
				continue
			}
			hits := make([]closedHit, 0, len(body.Results))
			for _, result := range body.Results {
				hits = append(hits, closedHit{kind: result.Kind, id: result.ID})
			}
			captured = append(captured, closedRequest{reader: reader, form: form.name, statements: kept, hits: hits})
		}
	}

	bench.policies(false)
	bench.requireControls(false)
	if os.Getenv("CLOSED_BENCH_PLANS_ONLY") != "" {
		// A database restored from a dump is the seeded one only where its plans are: each statement's plan as the
		// owner, to hold beside the owner's TIME line of the run on the seeded database.
		for _, request := range captured {
			for index, statement := range request.statements {
				scans, _ := bench.explain(request.key(index), statement, closedOwner(), false)
				t.Logf("PLANONLY key=%s scans=%q", request.key(index), scans)
			}
		}
		return
	}
	results := map[string]map[string]closedTiming{}
	for _, request := range captured {
		for index, statement := range request.statements {
			key := request.key(index)
			results[key] = map[string]closedTiming{}
			results[key]["owner"] = bench.measure(key, statement, closedOwner(), false)
			results[key]["app-open"] = bench.measure(key, statement, closedApp(request.reader), false)
			results[key]["ruled-owner"] = bench.measure(key, statement, closedRuledOwner(request.reader), true)
			if bench.sourced {
				results[key]["b1-source"] = bench.measure(key, statement, closedSourced(request.reader), false)
			}
		}
	}
	filterControl := map[string]string{}
	for _, request := range captured {
		if request.reader.login != closedBenchLimited {
			continue
		}
		for index, statement := range request.statements {
			filterControl[request.key(index)], _ = bench.rowsWithoutServerFilter(statement, closedApp(request.reader))
		}
	}
	if bench.sourced {
		bench.compareSourcedWithoutServerFilter(captured)
	}

	bench.policies(true)
	bench.requireControls(true)
	bench.indexControl(queries)
	for _, request := range captured {
		for index, statement := range request.statements {
			key := request.key(index)
			results[key]["app-policy"] = bench.measure(key, statement, closedApp(request.reader), false)
			if request.reader.name == "full" {
				results[key]["open-policy"] = bench.measure(key, statement, closedOpen(request.reader), false)
			}
		}
	}
	bench.compareWithoutServerFilter(captured, filterControl)
	bench.secondRead(captured)
	bench.summary(captured, results)
}

const (
	closedBenchFull    = "bench-full@example.com"
	closedBenchLimited = "bench-limited@example.com"
	closedBenchOwner   = "bench-owner@example.com"
	closedBenchSession = "ses_closedbench0001"
	closedBenchToken   = "closed-bench-agent-token"
)

func closedBenchRuns() int {
	if runs, err := strconv.Atoi(os.Getenv("CLOSED_BENCH_RUNS")); err == nil && runs > 0 {
		return runs
	}
	return 20
}

type closedBench struct {
	t        *testing.T
	database *store.Store
	runs     int

	projects     []string
	small, quiet string
	// sourced is whether the B1 arm's view exists.
	sourced bool
	full    closedReader
	limited closedReader
	agent   closedReader
	caller  *testserver.BrokerCaller
	author  string
	asOf    string
	tables  []string
}

type closedReader struct {
	name, login string
	viewer      store.Viewer
}

type closedHit struct{ kind, id string }

type closedRequest struct {
	reader     closedReader
	form       string
	statements []closedStatement
	hits       []closedHit
}

func (r closedRequest) key(index int) string {
	return fmt.Sprintf("%s/%s/%d", r.reader.name, r.form, index)
}

type closedStatement struct {
	sql      string
	args     []any
	settings []string
}

func (s closedStatement) class() string {
	lower := strings.ToLower(s.sql)
	switch {
	case strings.Contains(lower, "fused_lists as ("):
		return "fused"
	case strings.Contains(lower, "bm25_lengths"):
		return "one-list"
	case strings.Contains(lower, "select count(*) from (select 1 from search_items"):
		return "count"
	case strings.Contains(lower, "meaning_vectors"):
		return "meaning-vectors"
	case strings.Contains(lower, "search_word_projects"):
		return "word-projects"
	case strings.Contains(lower, "search_items s where s.project_key = any"):
		return "rows-reached"
	default:
		return "other"
	}
}

func (b *closedBench) logCorpus() {
	t, ctx := b.t, context.Background()
	rows, err := b.database.Pool.Query(ctx, `select coalesce(project_key, ''), kind, count(*) from search_items group by 1, 2 order by 1, 2`)
	if err != nil {
		t.Fatalf("count the corpus: %v", err)
	}
	type count struct {
		project, kind string
		n             int64
	}
	counts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (count, error) {
		var c count
		return c, row.Scan(&c.project, &c.kind, &c.n)
	})
	if err != nil {
		t.Fatalf("count the corpus: %v", err)
	}
	perProject := map[string]int64{}
	var total int64
	for _, c := range counts {
		t.Logf("CORPUS project=%q kind=%s items=%d", c.project, c.kind, c.n)
		perProject[c.project] += c.n
		total += c.n
	}
	t.Logf("CORPUS search_items=%d projects=%d", total, len(perProject))
	var vectors int64
	if err := b.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors`).Scan(&vectors); err != nil {
		t.Logf("CORPUS meaning_vectors unread: %v", err)
	} else {
		t.Logf("CORPUS meaning_vectors=%d", vectors)
	}
	for project := range perProject {
		if project != "" {
			b.projects = append(b.projects, project)
		}
	}
	sort.Slice(b.projects, func(i, j int) bool {
		if perProject[b.projects[i]] != perProject[b.projects[j]] {
			return perProject[b.projects[i]] < perProject[b.projects[j]]
		}
		return b.projects[i] < b.projects[j]
	})
	if len(b.projects) < 3 {
		t.Fatalf("the corpus holds %d projects, too few for a small, a private and other projects", len(b.projects))
	}
	b.small, b.quiet = b.projects[0], b.projects[1]
	t.Logf("CORPUS small=%s (%d items, the restricted member's) private=%s (%d items)", b.small, perProject[b.small], b.quiet, perProject[b.quiet])
	if err := b.database.Pool.QueryRow(ctx, `select author->>'id' from search_items where author->>'kind' = 'user' and project_key = $1
		group by 1 order by count(*) desc, 1 limit 1`, b.small).Scan(&b.author); err != nil {
		t.Fatalf("choose an author: %v", err)
	}
	var asOf time.Time
	if err := b.database.Pool.QueryRow(ctx, `select min(created_at) + (max(created_at) - min(created_at)) * 3 / 4 from issues`).Scan(&asOf); err != nil {
		t.Fatalf("choose a past time: %v", err)
	}
	b.asOf = asOf.UTC().Format(time.RFC3339Nano)
	b.tables = []string{"search_items", "search_items_bm25_terms", "search_items_unwritten", "search_items_queue", "search_word_projects", "search_word_counts", "search_item_lengths"}
	partitions, err := b.database.Pool.Query(ctx, `select c.relname from pg_inherits i join pg_class c on c.oid = i.inhrelid
		where i.inhparent = 'public.meaning_vectors'::regclass order by 1`)
	if err != nil {
		t.Fatalf("list the partitions of meaning_vectors: %v", err)
	}
	names, err := pgx.CollectRows(partitions, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the partitions of meaning_vectors: %v", err)
	}
	b.tables = append(b.tables, "meaning_vectors")
	b.tables = append(b.tables, names...)
	for _, table := range b.tables {
		var policies []string
		if err := b.database.Pool.QueryRow(ctx, `select coalesce(array_agg(polname::text order by polname), '{}') from pg_policy where polrelid = ('public.' || quote_ident($1))::regclass`, table).Scan(&policies); err != nil {
			t.Fatalf("read the policies of %s: %v", table, err)
		}
		var secured bool
		if err := b.database.Pool.QueryRow(ctx, `select relrowsecurity from pg_class where oid = ('public.' || quote_ident($1))::regclass`, table).Scan(&secured); err != nil {
			t.Fatalf("read the row security of %s: %v", table, err)
		}
		t.Logf("BEFORE table=%s row_security=%t policies=%v", table, secured, policies)
	}
}

func (b *closedBench) prepareReaders(deps core.Deps) {
	t := b.t
	testserver.SeedMember(t, b.database, deps, closedBenchFull, "full", "")
	testserver.SeedMember(t, b.database, deps, closedBenchLimited, "restricted", b.small)
	testserver.SeedMember(t, b.database, deps, closedBenchOwner, "full", "")
	testserver.MakeProjectPrivateFor(t, b.database, deps, b.quiet, closedBenchOwner)
	var visible []string
	for _, project := range b.projects {
		if project != b.quiet {
			visible = append(visible, project)
		}
	}
	b.full = closedReader{name: "full", login: closedBenchFull, viewer: store.Viewer{Sees: visible, Person: closedBenchFull, Open: true}}
	b.limited = closedReader{name: "limited", login: closedBenchLimited, viewer: store.Viewer{Sees: []string{b.small}, Person: closedBenchLimited}}
	b.agent = closedReader{name: "agent", login: closedBenchFull, viewer: store.Viewer{Sees: visible, Person: closedBenchFull, Session: closedBenchSession, Open: true}}
}

type closedForm struct {
	name, target string
	headers      map[string]string
	fullOnly     bool
}

func (b *closedBench) forms(queries []corpusReadsQuery) []closedForm {
	word := map[string]string{}
	for _, query := range queries {
		word[query.class] = query.text
	}
	medium := word["medium"]
	phrase := strings.Join(strings.Fields(word["sentence"])[:2], " ")
	search := func(values url.Values) string {
		if values.Get("limit") == "" {
			values.Set("limit", "20")
		}
		return "/api/v1/search?" + values.Encode()
	}
	results := func(values url.Values) string {
		values.Set("limit", "20")
		return "/api/v1/search/results?" + values.Encode()
	}
	return []closedForm{
		{name: "keyword-common", target: search(url.Values{"q": {word["common"]}, "keywords_only": {"true"}})},
		{name: "keyword-medium", target: search(url.Values{"q": {medium}, "keywords_only": {"true"}})},
		{name: "keyword-rare", target: search(url.Values{"q": {word["rare"]}, "keywords_only": {"true"}})},
		{name: "keyword-question", target: search(url.Values{"q": {word["question"]}, "keywords_only": {"true"}})},
		{name: "full-medium", target: search(url.Values{"q": {medium}})},
		{name: "full-medium-arms", target: search(url.Values{"q": {medium}}), headers: map[string]string{"Dispatch-Meaning-Vector-Arms": "on"}},
		{name: "meaning-only", target: search(url.Values{"q": {"zqxvbnmeaningword"}})},
		{name: "phrase", target: search(url.Values{"q": {`"` + phrase + `"`}, "keywords_only": {"true"}})},
		{name: "conditions-only", target: search(url.Values{"q": {"-" + medium}, "keywords_only": {"true"}})},
		{name: "author", target: search(url.Values{"q": {medium}, "keywords_only": {"true"}, "author": {b.author}})},
		{name: "author-full", target: search(url.Values{"q": {medium}, "author": {b.author}})},
		{name: "past-keyword", target: results(url.Values{"q": {medium}, "keywords_only": {"true"}, core.AsOfParameterForTest: {b.asOf}})},
		{name: "past-full", target: results(url.Values{"q": {medium}, core.AsOfParameterForTest: {b.asOf}})},
		{name: "one-project", target: search(url.Values{"q": {medium}, "keywords_only": {"true"}, "project": {b.small}})},
	}
}

var closedSearchTable = regexp.MustCompile(`\b(search_items|search_items_bm25_terms|search_items_unwritten|search_items_queue|search_item_lengths|search_word_projects|search_word_counts|search_term_queue|search_term_stats|search_term_totals|search_upkeep_[a-z_]+|meaning_vectors[a-z0-9_]*)\b`)

func closedSearchStatements(statements []closedStatement) []closedStatement {
	var kept []closedStatement
	for _, statement := range statements {
		lower := strings.ToLower(strings.TrimSpace(statement.sql))
		if !strings.HasPrefix(lower, "select") && !strings.HasPrefix(lower, "with") {
			continue
		}
		if strings.Contains(lower, "insert into") || strings.Contains(lower, "delete from") || strings.Contains(lower, "update ") && strings.Contains(lower, " set ") ||
			strings.Contains(lower, "for update") || strings.Contains(lower, "for share") || strings.Contains(lower, "pg_advisory") || strings.Contains(lower, "set_config(") {
			continue
		}
		if !closedSearchTable.MatchString(lower) {
			continue
		}
		kept = append(kept, statement)
	}
	return kept
}

// The rule of search_items, rendered for the table (dispatch_search_items_policy, the generator's text for "s").
func (b *closedBench) searchItemsRule() string {
	var rule string
	if err := b.database.Pool.QueryRow(context.Background(), `select public.dispatch_search_items_policy()`).Scan(&rule); err != nil {
		b.t.Fatalf("read the rule of search_items: %v", err)
	}
	return strings.ReplaceAll(rule, `"s".`, "")
}

// closedSourceRule judges a search item by its source row, whose table's policy applies for a request.
const closedSourceRule = `case s.kind
	when 'issue' then exists (select 1 from public.issues i where i.key = s.id)
	when 'document' then exists (select 1 from public.artifacts a where a.id = s.id::uuid)
	when 'comment' then exists (select 1 from public.comments c where c.id = s.id::uuid)
	when 'ask' then exists (select 1 from public.asks k where k.id = s.id::uuid)
	when 'message' then exists (select 1 from public.messages m where m.id = s.id::uuid)
	else false end`

const closedProjectRule = `project_key in (select unnest(((select public.dispatch_viewer_projects()))::text[]))`

func (b *closedBench) ruleOf(table string) string {
	switch {
	case table == "search_items":
		return b.searchItemsRule()
	case table == "search_items_bm25_terms" || table == "search_items_unwritten":
		return fmt.Sprintf(`exists (select from public.search_items s where s.kind = %[1]s.kind and s.id = %[1]s.id)`, pgx.Identifier{table}.Sanitize())
	case table == "search_items_queue":
		return `exists (select from public.search_items s where s.kind = search_items_queue.kind and s.id = search_items_queue.item_id)`
	case table == "search_item_lengths":
		return "true"
	default:
		return closedProjectRule
	}
}

func (b *closedBench) installPolicies() {
	t, ctx := b.t, context.Background()
	for _, table := range b.tables {
		name := "public." + pgx.Identifier{table}.Sanitize()
		for _, statement := range []string{
			`drop policy if exists closed_bench_app on ` + name,
			`drop policy if exists closed_bench_open on ` + name,
			`create policy closed_bench_app on ` + name + ` to dispatch_app using (` + b.ruleOf(table) + `)`,
			`create policy closed_bench_open on ` + name + ` to dispatch_open using (true)`,
		} {
			if _, err := b.database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("policy of %s: %v", table, err)
			}
		}
	}
	for _, statement := range []string{
		`grant execute on all functions in schema public to dispatch_app, dispatch_open`,
		`drop view if exists public.closed_bench_search_items_ruled`,
		// A view has no system columns; the statements select s.ctid, so the view names the table's.
		`create view public.closed_bench_search_items_ruled as select s.ctid as ctid, s.* from public.search_items s where ` + b.searchItemsRule(),
		`create or replace view public.closed_bench_meaning_vectors_ruled as select * from public.meaning_vectors where ` + closedProjectRule,
	} {
		if _, err := b.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("prepare the arms: %v", err)
		}
	}
	// B1: each candidate is judged at its source row in the same statement. The view runs with its caller's rights, so as
	// dispatch_app each source table's own policy judges the row with the reader's claims. A fault here leaves B1 out and
	// says so, and the other arms run.
	b.sourced = true
	for _, statement := range []string{
		`drop view if exists public.closed_bench_search_items_sourced`,
		`create view public.closed_bench_search_items_sourced with (security_invoker = true) as select s.ctid as ctid, s.* from public.search_items s where ` + closedSourceRule,
		`grant select on public.closed_bench_search_items_sourced, public.closed_bench_meaning_vectors_ruled to dispatch_app, dispatch_open`,
	} {
		if _, err := b.database.Pool.Exec(ctx, statement); err != nil {
			t.Logf("MISSING arm=b1-source prepare error=%q", sqlStateOf(err))
			b.sourced = false
			break
		}
	}
}

func (b *closedBench) policies(on bool) {
	t, ctx := b.t, context.Background()
	verb := "disable"
	if on {
		verb = "enable"
	}
	for _, table := range b.tables {
		if _, err := b.database.Pool.Exec(ctx, `alter table public.`+pgx.Identifier{table}.Sanitize()+` `+verb+` row level security`); err != nil {
			t.Fatalf("%s row security on %s: %v", verb, table, err)
		}
	}
	t.Logf("PHASE row_security_on_search_tables=%t", on)
}

// requireControls reads, as the restricted member under dispatch_app, the rows of search_items of projects it does
// not see: without the policies there are some, with them none. The first proves the second can fail.
func (b *closedBench) requireControls(on bool) {
	t, ctx := b.t, context.Background()
	tx, err := b.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the control: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := closedApp(b.limited).setUp(ctx, tx); err != nil {
		t.Fatalf("set up the control: %v", err)
	}
	var requestRole bool
	var user string
	if err := tx.QueryRow(ctx, `select public.dispatch_request_role(), current_user`).Scan(&requestRole, &user); err != nil {
		t.Fatalf("read the control's role: %v", err)
	}
	var others, own, vectors int64
	if err := tx.QueryRow(ctx, `select count(*) filter (where project_key is distinct from $1), count(*) filter (where project_key = $1) from search_items`, b.small).Scan(&others, &own); err != nil {
		t.Fatalf("control read: %v", err)
	}
	if err := tx.QueryRow(ctx, `select count(*) from meaning_vectors where project_key <> $1`, b.small).Scan(&vectors); err != nil {
		t.Fatalf("control read of meaning_vectors: %v", err)
	}
	t.Logf("CONTROL policies=%t role=%s request_role=%t search_items_of_other_projects=%d own=%d meaning_vectors_of_other_projects=%d", on, user, requestRole, others, own, vectors)
	if !requestRole || user != store.RequestRole {
		t.Fatalf("the control does not run as a request (%s, %t), so it measures nothing", user, requestRole)
	}
	if on && (others != 0 || vectors != 0) {
		t.Fatalf("under the policies the restricted member reads %d rows and %d vectors of other projects", others, vectors)
	}
	if !on && others == 0 {
		t.Fatalf("without the policies the restricted member reads no row of other projects, so the control cannot fail")
	}
	if own == 0 {
		t.Fatalf("the restricted member reads no row of its own project")
	}
}

type closedArm struct {
	name  string
	setUp func(ctx context.Context, tx pgx.Tx) error
	// rewrite, where set, changes the statement the arm sends (B1 reads search_items through its source rule).
	rewrite func(sql string) string
}

// closedSourced is B1: the request reads search_items, which has no policy, through a view that judges each
// candidate at its source row in the same statement, and meaning_vectors by the project rule.
func closedSourced(reader closedReader) closedArm {
	arm := closedRole(store.RequestRole, reader)
	arm.name = "b1-source"
	arm.rewrite = func(sql string) string {
		sql = closedItemsRead.ReplaceAllString(sql, "${1}${2}public.closed_bench_search_items_sourced${4}")
		return closedVectorsRead.ReplaceAllString(sql, "${1}${2}public.closed_bench_meaning_vectors_ruled${4}")
	}
	return arm
}

func closedOwner() closedArm {
	return closedArm{name: "owner", setUp: func(context.Context, pgx.Tx) error { return nil }}
}

func viewerSettings(ctx context.Context, tx pgx.Tx, viewer store.Viewer) error {
	_, err := tx.Exec(ctx, `select set_config('dispatch.viewer_sees', $1, true), set_config('dispatch.viewer_person', $2, true),
		set_config('dispatch.viewer_session', $3, true), set_config('dispatch.viewer_project', $4, true), set_config('dispatch.viewer_open', $5, true)`,
		strings.Join(viewer.Sees, ","), viewer.Person, viewer.Session, viewer.HeldTo, strconv.FormatBool(viewer.Open))
	return err
}

func closedRole(role string, reader closedReader) closedArm {
	return closedArm{name: role, setUp: func(ctx context.Context, tx pgx.Tx) error {
		if err := viewerSettings(ctx, tx, reader.viewer); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select set_config('role', set_config('dispatch.request_role', $1, true), true)`, role)
		return err
	}}
}

func closedApp(reader closedReader) closedArm  { return closedRole(store.RequestRole, reader) }
func closedOpen(reader closedReader) closedArm { return closedRole(store.OpenRole, reader) }

func closedRuledOwner(reader closedReader) closedArm {
	return closedArm{name: "ruled-owner", setUp: func(ctx context.Context, tx pgx.Tx) error {
		return viewerSettings(ctx, tx, reader.viewer)
	}}
}

var (
	closedItemsRead   = regexp.MustCompile(`(?i)\b(from|join)(\s+)(public\.)?search_items(\s)`)
	closedVectorsRead = regexp.MustCompile(`(?i)\b(from|join)(\s+)(public\.)?meaning_vectors(\s)`)
)

func closedRuled(sql string) string {
	sql = closedItemsRead.ReplaceAllString(sql, "${1}${2}public.closed_bench_search_items_ruled${4}")
	return closedVectorsRead.ReplaceAllString(sql, "${1}${2}public.closed_bench_meaning_vectors_ruled${4}")
}

type closedTiming struct {
	runs     []float64
	rows     int
	err      string
	scans    string
	planning float64
}

func (c closedTiming) median() float64 { return percentile(c.runs, 0.5) }
func (c closedTiming) p95() float64    { return percentile(c.runs, 0.95) }

func percentile(values []float64, at float64) float64 {
	if len(values) == 0 {
		return -1
	}
	sorted := slices.Clone(values)
	sort.Float64s(sorted)
	rank := int(at*float64(len(sorted))+0.999999) - 1
	return sorted[max(0, min(rank, len(sorted)-1))]
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func (b *closedBench) begin(ctx context.Context, statement closedStatement, arm closedArm) (pgx.Tx, error) {
	tx, err := b.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	for _, setting := range replayedSettings(statement.settings) {
		lower := strings.ToLower(setting)
		if strings.Contains(lower, "transaction") || strings.Contains(lower, "role") {
			continue
		}
		if _, err := tx.Exec(ctx, setting); err != nil {
			_ = tx.Rollback(ctx)
			return nil, fmt.Errorf("send the recorded settings: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `set local statement_timeout = '60s'`); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	if err := arm.setUp(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		return nil, fmt.Errorf("set up the arm: %w", err)
	}
	return tx, nil
}

func sqlStateOf(err error) string {
	if refused := store.ReadSQLState(err).PgError(); refused != nil {
		return "SQLSTATE " + refused.Code + " " + refused.Message
	}
	return err.Error()
}

func (b *closedBench) runOnce(statement closedStatement, arm closedArm, ruled bool, collect bool) (took time.Duration, rows []string, err error) {
	ctx := context.Background()
	tx, err := b.begin(ctx, statement, arm)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sql := statement.sql
	if ruled {
		sql = closedRuled(sql)
	}
	if arm.rewrite != nil {
		sql = arm.rewrite(sql)
	}
	args := replayArgs(sql, statement.args)
	started := time.Now()
	result, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return 0, nil, err
	}
	for result.Next() {
		if collect {
			values, err := result.Values()
			if err != nil {
				result.Close()
				return 0, nil, err
			}
			rows = append(rows, fmt.Sprint(values))
		} else {
			rows = append(rows, "")
		}
	}
	result.Close()
	if err := result.Err(); err != nil {
		return 0, nil, err
	}
	return time.Since(started), rows, nil
}

// replayArgs sends a statement that names not every one of its parameters with the types of its arguments, as
// PostgreSQL cannot find the type of a parameter the text never names (42P18). Other statements go as the server sent
// them.
func replayArgs(sql string, args []any) []any {
	for n := range len(args) {
		if !regexp.MustCompile(`\$` + strconv.Itoa(n+1) + `\b`).MatchString(sql) {
			return append([]any{pgx.QueryExecModeExec}, args...)
		}
	}
	return args
}

// closedParam is the parameter an error names.
var closedParam = regexp.MustCompile(`parameter (\$[0-9]+)`)

// logStatementFault names what a statement that failed as the owner was sent: the Go type of each argument, and the
// statement's text around the first use of the parameter the error names. The arguments' values are not printed.
func (b *closedBench) logStatementFault(key string, statement closedStatement, fault string) {
	types := make([]string, len(statement.args))
	for index, arg := range statement.args {
		types[index] = fmt.Sprintf("%T", arg)
	}
	around := ""
	if named := closedParam.FindStringSubmatch(fault); named != nil {
		for _, at := range regexp.MustCompile(regexp.QuoteMeta(named[1])+`\b`).FindAllStringIndex(statement.sql, 3) {
			around += fmt.Sprintf(" at=%d %q", at[0], statement.sql[max(0, at[0]-160):min(len(statement.sql), at[1]+80)])
		}
	}
	b.t.Logf("FAULT key=%s sql_bytes=%d args=%s settings=%d%s", key, len(statement.sql), strings.Join(types, ","), len(statement.settings), around)
}

func (b *closedBench) measure(key string, statement closedStatement, arm closedArm, ruled bool) closedTiming {
	var timing closedTiming
	took, rows, err := b.runOnce(statement, arm, ruled, false)
	if err != nil {
		timing.err = sqlStateOf(err)
		if arm.name == "owner" {
			b.logStatementFault(key, statement, timing.err)
		}
		b.t.Logf("TIME key=%s class=%s arm=%s error=%q", key, statement.class(), arm.name, timing.err)
		return timing
	}
	runs := b.runs
	if took > 2*time.Second {
		runs = 3
	}
	for range runs {
		took, rows, err = b.runOnce(statement, arm, ruled, false)
		if err != nil {
			timing.err = sqlStateOf(err)
			break
		}
		timing.runs = append(timing.runs, ms(took))
	}
	timing.rows = len(rows)
	timing.scans, timing.planning = b.explain(key, statement, arm, ruled)
	b.t.Logf("TIME key=%s class=%s arm=%s median_ms=%.2f p95_ms=%.2f runs=%d rows=%d planning_ms=%.2f scans=%q error=%q",
		key, statement.class(), arm.name, timing.median(), timing.p95(), len(timing.runs), timing.rows, timing.planning, timing.scans, timing.err)
	return timing
}

type closedPlanNode struct {
	NodeType     string           `json:"Node Type"`
	RelationName string           `json:"Relation Name"`
	IndexName    string           `json:"Index Name"`
	ActualLoops  float64          `json:"Actual Loops"`
	ActualRows   float64          `json:"Actual Rows"`
	Plans        []closedPlanNode `json:"Plans"`
}

func (b *closedBench) explain(key string, statement closedStatement, arm closedArm, ruled bool) (string, float64) {
	ctx := context.Background()
	tx, err := b.begin(ctx, statement, arm)
	if err != nil {
		return "unexplained: " + err.Error(), 0
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sql := statement.sql
	if ruled {
		sql = closedRuled(sql)
	}
	if arm.rewrite != nil {
		sql = arm.rewrite(sql)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+sql, replayArgs(sql, statement.args)...).Scan(&raw); err != nil {
		return "unexplained: " + sqlStateOf(err), 0
	}
	var plans []struct {
		Plan     closedPlanNode `json:"Plan"`
		Planning float64        `json:"Planning Time"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		return "unexplained: the plan does not read", 0
	}
	counts := map[string]int{}
	var walk func(node closedPlanNode)
	walk = func(node closedPlanNode) {
		if closedSearchTable.MatchString(node.RelationName) || strings.HasPrefix(node.RelationName, "closed_bench_") ||
			closedSearchTable.MatchString(node.IndexName) && node.IndexName != "" {
			name := node.NodeType + " on " + node.RelationName
			if node.IndexName != "" {
				name += " using " + node.IndexName
			}
			counts[name]++
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	walk(plans[0].Plan)
	var parts []string
	for name, n := range counts {
		parts = append(parts, fmt.Sprintf("%s x%d", name, n))
	}
	sort.Strings(parts)
	if os.Getenv("CLOSED_BENCH_PLANS") != "" {
		var text []string
		if tx2, err := b.begin(ctx, statement, arm); err == nil {
			rows, err := tx2.Query(ctx, "explain (analyze, buffers, settings) "+sql, statement.args...)
			if err == nil {
				for rows.Next() {
					var line string
					if rows.Scan(&line) == nil {
						text = append(text, line)
					}
				}
				rows.Close()
			}
			_ = tx2.Rollback(ctx)
		}
		for _, line := range text {
			b.t.Logf("PLAN key=%s arm=%s | %s", key, arm.name, line)
		}
	}
	return strings.Join(parts, "; "), plans[0].Planning
}

var closedAccessTest = "/* access test */ "

// withoutServerFilter takes the server's own project checks out of a statement: each access test turns true, and the
// list of projects names every project.
func (b *closedBench) withoutServerFilter(statement closedStatement) closedStatement {
	sql := statement.sql
	var out strings.Builder
	for {
		at := strings.Index(sql, closedAccessTest)
		if at < 0 {
			out.WriteString(sql)
			break
		}
		out.WriteString(sql[:at])
		rest := sql[at+len(closedAccessTest):]
		end := matchingParen(rest)
		if end < 0 {
			out.WriteString(sql[at:])
			break
		}
		out.WriteString("(true)")
		sql = rest[end+1:]
	}
	args := slices.Clone(statement.args)
	if len(args) > 1 {
		switch args[1].(type) {
		case []string:
			args[1] = slices.Clone(b.projects)
		case string:
			args[1] = ""
		}
	}
	return closedStatement{sql: out.String(), args: args, settings: statement.settings}
}

func matchingParen(text string) int {
	if !strings.HasPrefix(text, "(") {
		return -1
	}
	depth, quoted := 0, false
	for index := range len(text) {
		switch c := text[index]; {
		case c == '\'':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				return index
			}
		}
	}
	return -1
}

func (b *closedBench) rowsWithoutServerFilter(statement closedStatement, arm closedArm) (string, [][]any) {
	rows, values, err := b.valuesOf(b.withoutServerFilter(statement), arm)
	if err != nil {
		return "error: " + sqlStateOf(err), nil
	}
	sort.Strings(rows)
	return strings.Join(rows, "\n"), values
}

// compareSourcedWithoutServerFilter is the architect's test for B1: each statement of the restricted member, with the
// server's own project checks taken out, read through the source rule; it must name no hidden item. The owner's rows
// of the same statement without the checks are the control, which names hidden items.
func (b *closedBench) compareSourcedWithoutServerFilter(captured []closedRequest) {
	t := b.t
	hidden := b.hiddenFrom(b.small)
	var equal, differ, failed, leaked, controlLeaked int
	for _, request := range captured {
		if request.reader.login != closedBenchLimited {
			continue
		}
		for index, statement := range request.statements {
			key := request.key(index)
			_, owned, err := b.runOnce(statement, closedOwner(), false, true)
			if err != nil {
				failed++
				continue
			}
			sort.Strings(owned)
			want := strings.Join(owned, "\n")
			got, values := b.rowsWithoutServerFilter(statement, closedSourced(request.reader))
			_, controlValues, controlErr := b.valuesOf(b.withoutServerFilter(statement), closedOwner())
			hiddenControl := -1
			if controlErr == nil {
				hiddenControl = hiddenRows(controlValues, hidden)
			}
			hiddenSourced := hiddenRows(values, hidden)
			leaked += hiddenSourced
			controlLeaked += max(hiddenControl, 0)
			if got == want {
				equal++
			} else {
				differ++
			}
			t.Logf("FILTER B1 key=%s class=%s rows=%d equal=%t only_b1=%d only_server=%d hidden_rows_b1=%d hidden_rows_control=%d",
				key, statement.class(), len(owned), got == want, onlyIn(got, want), onlyIn(want, got), hiddenSourced, hiddenControl)
		}
	}
	t.Logf("FILTER B1 SUMMARY equal=%d differ=%d errors=%d hidden_rows_b1=%d hidden_rows_control=%d", equal, differ, failed, leaked, controlLeaked)
}

// valuesOf runs a statement once and answers each row printed, and its values.
func (b *closedBench) valuesOf(statement closedStatement, arm closedArm) ([]string, [][]any, error) {
	ctx := context.Background()
	tx, err := b.begin(ctx, statement, arm)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sql := statement.sql
	if arm.rewrite != nil {
		sql = arm.rewrite(sql)
	}
	result, err := tx.Query(ctx, sql, replayArgs(sql, statement.args)...)
	if err != nil {
		return nil, nil, err
	}
	var rows []string
	var values [][]any
	for result.Next() {
		row, err := result.Values()
		if err != nil {
			result.Close()
			return nil, nil, err
		}
		rows = append(rows, fmt.Sprint(row))
		values = append(values, row)
	}
	result.Close()
	return rows, values, result.Err()
}

// hiddenFrom is every name of an item the reader may not read, as the owner reads them: the id and the node id of
// each search item outside the reader's project, and each meaning vector's id and owner there.
func (b *closedBench) hiddenFrom(project string) map[string]bool {
	ctx := context.Background()
	hidden := map[string]bool{}
	rows, err := b.database.Pool.Query(ctx, `
		select s.id from search_items s where s.subject_project is distinct from $1
		union select s.node_id from search_items s where s.subject_project is distinct from $1
		union select v.id from meaning_vectors v where v.project_key <> $1
		union select v.owner_id from meaning_vectors v where v.project_key <> $1`, project)
	if err != nil {
		b.t.Fatalf("read the names of the hidden items: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			b.t.Fatalf("read a name of a hidden item: %v", err)
		}
		hidden[name] = true
	}
	if err := rows.Err(); err != nil {
		b.t.Fatalf("read the names of the hidden items: %v", err)
	}
	return hidden
}

// hiddenRows counts the rows that name a hidden item in any of their values, a value that is a list by each element.
func hiddenRows(values [][]any, hidden map[string]bool) int {
	var count int
	var names func(value any) bool
	names = func(value any) bool {
		switch v := value.(type) {
		case nil:
			return false
		case []any:
			return slices.ContainsFunc(v, names)
		case [16]byte:
			return hidden[fmt.Sprintf("%x-%x-%x-%x-%x", v[0:4], v[4:6], v[6:8], v[8:10], v[10:16])]
		default:
			return hidden[fmt.Sprint(v)]
		}
	}
	for _, row := range values {
		if slices.ContainsFunc(row, names) {
			count++
		}
	}
	return count
}

// onlyIn counts the lines of a that b lacks, each line as often as it is there.
func onlyIn(a, b string) int {
	held := map[string]int{}
	for line := range strings.SplitSeq(b, "\n") {
		held[line]++
	}
	var count int
	for line := range strings.SplitSeq(a, "\n") {
		if held[line] > 0 {
			held[line]--
			continue
		}
		count++
	}
	return count
}

func (b *closedBench) compareWithoutServerFilter(captured []closedRequest, control map[string]string) {
	t := b.t
	var same, differ, controlDiffers, failed, leaked, controlLeaked int
	hidden := b.hiddenFrom(b.small)
	if len(hidden) == 0 {
		t.Fatalf("no item is hidden from the reader of %s, so the count of hidden rows could not fail", b.small)
	}
	t.Logf("FILTER hidden_names=%d", len(hidden))
	for _, request := range captured {
		if request.reader.login != closedBenchLimited {
			continue
		}
		for index, statement := range request.statements {
			key := request.key(index)
			_, owned, err := b.runOnce(statement, closedOwner(), false, true)
			if err != nil {
				t.Logf("FILTER key=%s owner error=%q", key, sqlStateOf(err))
				failed++
				continue
			}
			sort.Strings(owned)
			want := strings.Join(owned, "\n")
			got, values := b.rowsWithoutServerFilter(statement, closedApp(request.reader))
			equal := got == want
			controlEqual := control[key] == want
			// The control: the same statement without the server's filter as the owner, whom no policy holds.
			_, controlValues, controlErr := b.valuesOf(b.withoutServerFilter(statement), closedOwner())
			hiddenPolicy, hiddenControl := hiddenRows(values, hidden), -1
			if controlErr == nil {
				hiddenControl = hiddenRows(controlValues, hidden)
			}
			leaked += hiddenPolicy
			controlLeaked += max(hiddenControl, 0)
			if equal {
				same++
			} else {
				differ++
			}
			if !controlEqual {
				controlDiffers++
			}
			t.Logf("FILTER key=%s class=%s rows=%d policy_without_filter_equal=%t no_policy_without_filter_equal=%t only_policy=%d only_server=%d hidden_rows_policy=%d hidden_rows_control=%d",
				key, statement.class(), len(owned), equal, controlEqual, onlyIn(got, want), onlyIn(want, got), hiddenPolicy, hiddenControl)
		}
	}
	t.Logf("FILTER SUMMARY equal=%d differ=%d errors=%d control_differs=%d hidden_rows_policy=%d hidden_rows_control=%d", same, differ, failed, controlDiffers, leaked, controlLeaked)
}

// indexControl runs two statements whose plans the policies must change or keep: a text match counts with the GIN
// index as the owner, and a request under the policy cannot use it.
func (b *closedBench) indexControl(queries []corpusReadsQuery) {
	rare := ""
	for _, query := range queries {
		if query.class == "rare" {
			rare = query.text
		}
	}
	statement := closedStatement{sql: `select count(*) from (select 1 from search_items s where s.search @@ plainto_tsquery('english', $1) limit 1001) matched`, args: []any{rare}}
	for _, arm := range []closedArm{closedOwner(), closedApp(b.full), closedApp(b.limited)} {
		b.measure("control/gin-count/"+arm.name, statement, arm, false)
	}
	byProject := closedStatement{sql: `select count(*) from (select 1 from search_items s where s.project_key = $1 limit 1001) matched`, args: []any{b.small}}
	for _, arm := range []closedArm{closedOwner(), closedApp(b.limited)} {
		b.measure("control/project-count/"+arm.name, byProject, arm, false)
	}
}

// secondRead measures what the second read of the second design adds: each hit of a page, and 1,000 items for a count,
// read again from their own tables on the request pool.
func (b *closedBench) secondRead(captured []closedRequest) {
	t, ctx := b.t, context.Background()
	for _, reader := range []closedReader{b.full, b.limited, b.agent} {
		var page []closedHit
		for _, request := range captured {
			if request.reader.name == reader.name && request.form == "keyword-common" {
				page = request.hits
			}
		}
		var many []closedHit
		rows, err := b.database.Pool.Query(ctx, `select kind, id from search_items where project_key = any($1) and kind in ('issue','comment','ask','message','document') order by written_at desc limit 1000`, reader.viewer.Sees)
		if err != nil {
			t.Fatalf("choose the items of a count: %v", err)
		}
		for rows.Next() {
			var hit closedHit
			if err := rows.Scan(&hit.kind, &hit.id); err != nil {
				t.Fatalf("choose the items of a count: %v", err)
			}
			many = append(many, hit)
		}
		rows.Close()
		for _, set := range []struct {
			name string
			hits []closedHit
		}{{"page", page}, {"count", many}} {
			byKind := map[string][]string{}
			for _, hit := range set.hits {
				byKind[hit.kind] = append(byKind[hit.kind], hit.id)
			}
			// Each source is found by its key (the uuid arrays are cast once, so the primary keys serve). A count reads the
			// rows; a page reads every column of each row, more than it shows, so its time is an upper bound.
			read := "count(*)"
			if set.name == "page" {
				read = "coalesce(sum(octet_length(x::text)), 0)"
			}
			statement := closedStatement{sql: `select (select ` + read + ` from issues x where x.key = any($1::text[]))
				+ (select ` + read + ` from comments x where x.id = any($2::text[]::uuid[]) and x.deleted_at is null)
				+ (select ` + read + ` from asks x where x.id = any($3::text[]::uuid[]))
				+ (select ` + read + ` from messages x where x.id = any($4::text[]::uuid[]) and x.deleted_at is null)
				+ (select ` + read + ` from artifacts x where x.id = any($5::text[]::uuid[]))`,
				args: []any{byKind["issue"], byKind["comment"], byKind["ask"], byKind["message"], byKind["document"]}}
			for _, arm := range []closedArm{closedOwner(), closedApp(reader)} {
				b.measure(fmt.Sprintf("second-read/%s/%s/%d", reader.name, set.name, len(set.hits)), statement, arm, false)
			}
		}
	}
}

func (b *closedBench) summary(captured []closedRequest, results map[string]map[string]closedTiming) {
	t := b.t
	arms := []string{"owner", "app-open", "ruled-owner", "b1-source", "app-policy", "open-policy"}
	missing := 0
	for _, request := range captured {
		for _, arm := range arms {
			if arm == "open-policy" && request.reader.name != "full" {
				continue
			}
			for index := range request.statements {
				if timing, ok := results[request.key(index)][arm]; !ok || timing.err != "" || len(timing.runs) == 0 {
					missing++
					t.Logf("MISSING reader=%s form=%s statement=%d arm=%s", request.reader.name, request.form, index, arm)
				}
			}
		}
		if len(request.statements) == 0 {
			missing++
			t.Logf("MISSING reader=%s form=%s statements=0", request.reader.name, request.form)
		}
	}
	t.Logf("COVERAGE requests=%d missing=%d", len(captured), missing)
	for _, request := range captured {
		line := fmt.Sprintf("SUMMARY reader=%s form=%s statements=%d", request.reader.name, request.form, len(request.statements))
		for _, arm := range arms {
			var sums []float64
			broken := false
			present := false
			for index := range request.statements {
				timing, ok := results[request.key(index)][arm]
				if !ok {
					continue
				}
				present = true
				if timing.err != "" {
					broken = true
					break
				}
				for run, took := range timing.runs {
					if run >= len(sums) {
						sums = append(sums, 0)
					}
					sums[run] += took
				}
			}
			switch {
			case !present:
			case broken:
				line += fmt.Sprintf(" %s=error", arm)
			default:
				line += fmt.Sprintf(" %s=%.2f/%.2f", arm, percentile(sums, 0.5), percentile(sums, 0.95))
			}
		}
		t.Log(line)
	}
}

type closedTablesRecorder struct {
	mu       sync.Mutex
	settings map[*pgx.Conn][]string
	captured []closedStatement
	// failed is each statement the server sent that PostgreSQL refused during a request: a route can answer 200
	// without the part that failed.
	failed []string
}

func (r *closedTablesRecorder) record(conn *pgx.Conn, sql string, args []any) {
	lower := strings.ToLower(strings.TrimSpace(sql))
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case strings.HasPrefix(lower, "begin"):
		r.settings[conn] = nil
	case strings.HasPrefix(lower, "set ") || strings.HasPrefix(lower, "reset "):
		r.settings[conn] = append(r.settings[conn], sql)
	default:
		r.captured = append(r.captured, closedStatement{sql: sql, args: append([]any(nil), args...), settings: append([]string(nil), r.settings[conn]...)})
	}
}

func (r *closedTablesRecorder) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.record(conn, data.SQL, data.Args)
	return ctx
}

func (r *closedTablesRecorder) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	r.fault(data.Err)
}

func (r *closedTablesRecorder) fault(err error) {
	if err == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = append(r.failed, sqlStateOf(err))
}

func (r *closedTablesRecorder) takeFaults() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.failed
	r.failed = nil
	return taken
}

func (r *closedTablesRecorder) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *closedTablesRecorder) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.record(conn, data.SQL, data.Args)
	r.fault(data.Err)
}

func (r *closedTablesRecorder) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (r *closedTablesRecorder) reset() {
	r.mu.Lock()
	r.captured = nil
	r.mu.Unlock()
}

func (r *closedTablesRecorder) take() []closedStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.captured
	r.captured = nil
	return taken
}

func newClosedTablesHandler(t *testing.T, database *store.Store, embedder embed.Embedder, broker *events.Broker, tokens *ciphertokentest.StubBroker) (http.Handler, core.Deps) {
	t.Helper()
	documentService := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: apitest.TestOrigins, Settle: time.Hour,
	})
	apitest.ShutDownAtEnd(t, documentService)
	input := api.DepsInput{
		Store:       database,
		Identity:    apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      broker,
	}
	input.BrokerTokens = apitest.StubBrokerTokens(t, tokens)(database)
	input.Embedder = embedder
	input.SearchOneKeywordList = true
	input.SearchLiveMean = os.Getenv("CLOSED_BENCH_LIVE_MEAN") != ""
	input.MeaningVectorArms = os.Getenv("CLOSED_BENCH_VECTOR_ARMS") != ""
	deps, err := api.NewDeps(input)
	if err != nil {
		t.Fatalf("create the API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, api.Register(mux, t.Context(), deps).Wait)
	return mux, deps
}
