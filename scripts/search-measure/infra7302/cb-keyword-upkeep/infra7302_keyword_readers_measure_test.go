package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// readerMark is the context key a statement's reader rides under: each request the probe's handler
// serves while a reader runs, and each direct call of a reader, carries the reader's name.
type readerMark struct{}

// readerStatement is one statement a reader sent, as the pool's tracer saw it.
type readerStatement struct {
	window string
	marked bool
	sql    string
	args   []any
	batch  bool
	err    string
}

// readerProbe records every statement of the server's pool while a window is open: under the
// window's reader where the statement's context carries the reader's mark, and as unmarked
// otherwise, so a statement no request or call of the reader sent is listed apart.
type readerProbe struct {
	mu         sync.Mutex
	window     string
	statements []*readerStatement
}

type readerStatementKey struct{}

func (p *readerProbe) open(window string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.window = window
}

func (p *readerProbe) current() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.window
}

func (p *readerProbe) record(ctx context.Context, sql string, args []any, batch bool) *readerStatement {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.window == "" {
		return nil
	}
	mark, _ := ctx.Value(readerMark{}).(string)
	statement := &readerStatement{window: p.window, marked: mark == p.window, sql: sql, args: slices.Clone(args), batch: batch}
	p.statements = append(p.statements, statement)
	return statement
}

func (p *readerProbe) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if statement := p.record(ctx, data.SQL, data.Args, false); statement != nil {
		return context.WithValue(ctx, readerStatementKey{}, statement)
	}
	return ctx
}

func (p *readerProbe) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if statement, ok := ctx.Value(readerStatementKey{}).(*readerStatement); ok && data.Err != nil {
		p.mu.Lock()
		statement.err = data.Err.Error()
		p.mu.Unlock()
	}
}

func (p *readerProbe) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (p *readerProbe) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if statement := p.record(ctx, data.SQL, data.Args, true); statement != nil && data.Err != nil {
		p.mu.Lock()
		statement.err = data.Err.Error()
		p.mu.Unlock()
	}
}

func (p *readerProbe) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// marking marks each request it serves with the open window, the reader that sends it.
func (p *readerProbe) marking(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if window := p.current(); window != "" {
			r = r.WithContext(context.WithValue(r.Context(), readerMark{}, window))
		}
		next.ServeHTTP(w, r)
	})
}

// readerCall is one run of a reader: its group (present search, the related-item check, the
// near-copy gate, the related terms, the related-terms refresh, searchItemSources), its name, and
// what it runs with ctx marked as its own.
type readerCall struct {
	group, name string
	run         func(ctx context.Context) string
}

// TestMeasureTheKeywordReadersOfThePresent lists, into $MEASURE_OUT/keyword-readers.jsonl, each
// statement each keyword reader of the present sends on the hidden-rows fixture of the head, with
// each relation and index that its plan (EXPLAIN (FORMAT JSON) with its own arguments) reads and
// each column of interest that its column read (readerColumnProbes) finds it reads: present search
// on each route and in each statement form, the related-item check on each route, the near-copy
// gate, the related terms as each picker picks them, each run again while a change of each kind
// waits in search_items_queue; apart from them, the related-terms refresh, a pass of it and of its
// leased loop; and the worker's drain, whose statements are searchItemSources'. It fails only
// where a reader cannot be reached; what each statement reads is read from the lines.
func TestMeasureTheKeywordReadersOfThePresent(t *testing.T) {
	out := os.Getenv("MEASURE_OUT")
	if out == "" {
		t.Fatalf("could not run: MEASURE_OUT names no directory for the statement list, and a skip measures nothing")
	}
	ctx := testwait.Context(t)
	database := storetest.OpenFilled(t, hiddenRowsBaseFilled(t))
	database.TextVersionsReachMargin = asOfReachMargin
	probe := &readerProbe{}
	options := hiddenRowsServerOptions(t, database)
	options.tracer = probe
	handler, traced, deps, served := newRegisteredTestServer(t, options)
	w := &hiddenTwinWorld{
		side: "measure", handler: probe.marking(handler), database: traced, deps: deps, served: served,
		base:   readHiddenRowsBase(t, database),
		hidden: map[string]map[string]bool{hiddenRowsReader: {}, hiddenRowsScopedReader: {}, hiddenRowsRestrictedReader: {}},
		labels: map[string]string{},
	}
	w.addRowsOfAnotherProject(t)
	w.settle(t)
	drainSearchItems(t, ctx, traced)

	viewers := map[string]model.Viewer{}
	for _, login := range []string{hiddenRowsReader, hiddenRowsRestrictedReader} {
		viewers[login] = w.viewer(t, login)
	}
	calls := keywordReaderCalls(t, w, viewers)
	ran := []map[string]any{}
	run := func(suffix string, list []readerCall) {
		for _, call := range list {
			window := call.group + ": " + call.name + suffix
			probe.open(window)
			outcome := call.run(context.WithValue(ctx, readerMark{}, window))
			// A request's detached writes, such as its search record, belong to its window.
			awaitBackgroundWrites(t, served)
			probe.open("")
			ran = append(ran, map[string]any{"window": window, "group": call.group, "outcome": outcome})
		}
	}
	run("", calls)

	host := w.base.host
	queuedIssue := w.createIssue(t, "HOME", "Aurora tidewater queued survey", "Aurora tidewater queued spec.")
	createThreadComment(t, w.handler, host, map[string]any{"body": "Aurora tidewater queued comment."}, "alice")
	createSearchAsk(t, w.handler, host, "Aurora tidewater queued question?", "Yes", "No")
	createIssueMessage(t, w.handler, host, map[string]any{"body": "Tidewater aurora queued message."}, "alice")
	document := createProjectDocument(t, w.handler, "HOME", "Queued tidewater notes", "# Queued tidewater notes\n\nAurora tidewater queued notes.\n").ID
	w.write(t, http.MethodPost, "/api/v1/artifacts/"+w.base.document+"/edits", insertAtEnd("Aurora tidewater queued paragraph."), "alice", http.StatusOK)
	settleDocumentNow(t, w.documents(), traced, w.base.document)
	settleDocumentNow(t, w.documents(), traced, document)
	w.settle(t)
	var queued []string
	rows, err := database.Pool.Query(ctx, `select kind || ' ' || id from search_items_queue order by 1`)
	if err == nil {
		queued, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatalf("could not reach the queued readers: read search_items_queue: %v", err)
	}
	run(" (with a change of each kind queued)", calls)

	run("", []readerCall{
		{group: "searchItemSources", name: "the worker's drain of the queued changes (DrainSearchItemsQueue)", run: func(ctx context.Context) string {
			drainSearchItems(t, ctx, traced)
			return fmt.Sprintf("drained %d queued rows (issue %s among them)", len(queued), queuedIssue.Key)
		}},
		{group: "the related-terms refresh", name: "RefreshEverySearchTermStats", run: func(ctx context.Context) string {
			outcome, err := RefreshEverySearchTermStats(ctx, traced.Pool)
			return fmt.Sprintf("outcome %+v, error %v", outcome, err)
		}},
		{group: "the related-terms refresh", name: "RunSearchTermStatsRefresh, one leased pass", run: func(ctx context.Context) string {
			return runOneLeasedRefresh(t, probe, ctx, traced)
		}},
	})

	written := writeReaderStatements(t, filepath.Join(out, "keyword-readers.jsonl"), database, probe, ran, queued)
	t.Logf("KEYWORD_READERS_MEASUREMENT %s", written)
}

// runOneLeasedRefresh runs the refresh's leased loop with ctx until one pass has run its queue
// sweep, then stops it.
func runOneLeasedRefresh(t *testing.T, probe *readerProbe, ctx context.Context, traced *store.Store) string {
	t.Helper()
	loop, stop := context.WithCancel(ctx)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		RunSearchTermStatsRefresh(loop, traced.Pool, time.Hour, storetest.Leases(t, traced.Pool))
	}()
	window := probe.current()
	testwait.Until(t, "the leased refresh to sweep its queue once", func() (string, bool) {
		probe.mu.Lock()
		defer probe.mu.Unlock()
		for _, statement := range probe.statements {
			if statement.window == window && statement.sql == searchTermQueueSweep {
				return "swept", true
			}
		}
		return "no sweep yet", false
	})
	stop()
	testwait.Receive(t, "the leased refresh to stop", returned)
	return "one pass ran and was stopped"
}

// keywordReaderCalls is each keyword reader of the present, as the hidden-rows walk calls it
// (hiddenRowsReads, hiddenRowsTermsAndGateReads), each answer read for its status alone.
func keywordReaderCalls(t *testing.T, w *hiddenTwinWorld, viewers map[string]model.Viewer) []readerCall {
	t.Helper()
	query := url.QueryEscape(hiddenTwinQuery)
	meaning := url.QueryEscape(hiddenRowsMeaningQuery)
	limit := fmt.Sprintf("&limit=%d", searchMaxLimit)
	get := func(group, name, target, login string) readerCall {
		return readerCall{group: group, name: name, run: func(ctx context.Context) string {
			response := dispatchRequest(t, w.handler, http.MethodGet, target, nil, login)
			return fmt.Sprintf("GET %s as %s: %d", target, login, response.Code)
		}}
	}
	var calls []readerCall
	const search = "present search"
	for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
		since := hiddenRowsSince(route)
		calls = append(calls,
			get(search, route+", keywords_only", route+"?q="+query+"&keywords_only=true"+limit, hiddenRowsReader),
			get(search, route+", full", route+"?q="+query+limit, hiddenRowsReader),
			get(search, route+", the meaning list of every project", route+"?q="+meaning+limit, hiddenRowsReader),
			get(search, route+", keywords_only, of the items updated since 2000", route+"?q="+query+"&keywords_only=true"+since+limit, hiddenRowsReader),
			get(search, route+", full, of the items updated since 2000", route+"?q="+query+since+limit, hiddenRowsReader),
			get(search, route+", a restricted member's keywords_only search", route+"?q="+query+"&keywords_only=true"+limit, hiddenRowsRestrictedReader),
			get(search, route+", a restricted member's full search", route+"?q="+query+limit, hiddenRowsRestrictedReader),
		)
	}
	results := "/api/v1/search/results?q="
	calls = append(calls,
		get(search, "the meaning list of one project", results+meaning+"&project=HOME"+limit, hiddenRowsReader),
		get(search, "the meaning list with status set", results+meaning+"&status=triage"+limit, hiddenRowsReader),
		get(search, "the meaning list with author set", results+meaning+"&author=alice"+limit, hiddenRowsReader),
		get(search, "the meaning list with updated_since set", results+meaning+"&updated_since=2000-01-01T00:00:00Z"+limit, hiddenRowsReader),
		get(search, "the meaning list of two projects", "/api/v2/search-results?q="+meaning+"&project=HOME&project=SIDE"+limit, hiddenRowsReader),
		get(search, "keywords_only, one project", results+query+"&project=HOME&keywords_only=true"+limit, hiddenRowsReader),
		get(search, "keywords_only, two projects", "/api/v2/search-results?q="+query+"&project=HOME&project=SIDE&keywords_only=true"+limit, hiddenRowsReader),
		get(search, "keywords_only, with status set", results+query+"&status=triage&keywords_only=true"+limit, hiddenRowsReader),
		get(search, "keywords_only, with author set", results+query+"&author=alice&keywords_only=true"+limit, hiddenRowsReader),
		readerCall{group: search, name: "the answerer's search of HOME (goingSearch)", run: func(ctx context.Context) string {
			asking := httptest.NewRequest(http.MethodPost, "/api/v1/going/requests", nil)
			found, err := w.served.goingSearch(searchorigin.ForAnswerRun(asking), "HOME",
				model.Actor{Kind: "user", ID: hiddenRowsReader}, model.BrowserActor(hiddenRowsReader))(ctx, hiddenTwinQuery)
			return fmt.Sprintf("%d hits, error %v", len(found.Hits), err)
		}},
	)
	check := map[string]any{"title": hiddenRowsCheckTitle, "text": hiddenRowsCheckText}
	checkQuery := url.Values{"title": {hiddenRowsCheckTitle}, "text": {hiddenRowsCheckText}}.Encode()
	related := func(name, method, target string, body any) readerCall {
		return readerCall{group: "the related-item check", name: name, run: func(ctx context.Context) string {
			response := dispatchRequest(t, w.handler, method, target, body, hiddenRowsReader)
			return fmt.Sprintf("%s %s as %s: %d", method, target, hiddenRowsReader, response.Code)
		}}
	}
	calls = append(calls,
		related("POST /api/v1/projects/{key}/related", http.MethodPost, "/api/v1/projects/HOME/related", check),
		related("GET /api/v1/projects/{key}/related", http.MethodGet, "/api/v1/projects/HOME/related?"+checkQuery, nil),
		related("POST /api/v2/projects/{key}/related-searches", http.MethodPost, "/api/v2/projects/HOME/related-searches?include=other_projects", check),
	)
	reader := model.Actor{Kind: "user", ID: hiddenRowsReader}
	gate := func(name, title, spec string) readerCall {
		return readerCall{group: "the near-copy gate", name: name, run: func(ctx context.Context) string {
			answer := w.served.duplicateGate(withHeldViewer(ctx, viewers[hiddenRowsReader]), reader, "HOME", title, spec, nil)
			return fmt.Sprintf("not_made %q, %d candidates", answer.NotMade, len(answer.Candidates))
		}}
	}
	calls = append(calls,
		gate("duplicateGate, the create no readable row copies", hiddenRowsLetInTitle, hiddenRowsLetInSpec),
		gate("duplicateGate, the create a readable issue copies", hiddenRowsRefusedTitle, hiddenRowsRefusedSpec),
		readerCall{group: "the near-copy gate", name: "the refused create through POST /api/v1/issues", run: func(ctx context.Context) string {
			response := dispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": "HOME", "title": hiddenRowsRefusedTitle, "spec": hiddenRowsRefusedSpec}, hiddenRowsReader)
			return fmt.Sprintf("POST /api/v1/issues as %s: %d", hiddenRowsReader, response.Code)
		}},
	)
	terms := func(name, title, text string, who model.Actor, drop bool) readerCall {
		return readerCall{group: "the related terms", name: name, run: func(ctx context.Context) string {
			picked, err := w.served.pickRelatedTerms(ctx, w.database.Pool, "HOME", text, title, relatedExclusion{}, who, viewers[hiddenRowsReader], drop)
			return fmt.Sprintf("%d terms over %d items, error %v", len(picked.Terms), picked.Items, err)
		}}
	}
	calls = append(calls,
		terms("pickRelatedTerms as the related-item check picks them", hiddenRowsCheckTitle, hiddenRowsCheckTitle+"\n"+hiddenRowsCheckText, model.Actor{}, dropUnheldTerms),
		terms("pickRelatedTerms as the near-copy gate picks them", hiddenRowsLetInTitle, duplicateGateText(hiddenRowsLetInTitle, hiddenRowsLetInSpec), reader, priceUnheldTerms),
	)
	return calls
}

// readerRelation is one relation a plan reads, under the alias the plan gives it.
type readerRelation struct {
	Relation string `json:"relation"`
	Alias    string `json:"alias"`
}

// readerPlan is what one statement reads: its plan's relations, indexes and function scans, and
// the columns of interest its column read (readerColumnProbes) finds.
type readerPlan struct {
	Relations []readerRelation `json:"relations"`
	Indexes   []string         `json:"indexes"`
	Functions []string         `json:"functions"`
	// Columns are the columns of interest the statement reads: each per-table search column,
	// issues.title_lexemes, document_search.search and search_items.search.
	Columns []string `json:"columns"`
	// NamedNotRead are the columns of interest the statement names only through `select *` of a
	// lateral sub-select whose column no other part of the statement reads.
	NamedNotRead []readerNamedColumn `json:"columns_named_not_read"`
}

// readerNamedColumn is a column a statement names and does not read, with each line of the head's
// source that holds one of the statement's `select *` sub-selects that name it.
type readerNamedColumn struct {
	Column  string   `json:"column"`
	Through []string `json:"through"`
}

// readerColumnProbe is a role that holds every privilege on each table, view, sequence and routine
// of the database but SELECT on its denied columns, each on its relation and that relation's
// partitions. PostgreSQL checks a statement's column privileges when its executor starts, which a
// plain EXPLAIN runs, so under the role EXPLAIN of a statement that names a denied column fails
// with "permission denied for table <relation>", and of any other statement succeeds. The check
// covers each column the statement names after views are expanded and SQL functions inlined, in a
// branch the planner prunes too, but not one named only in a CTE no part of the statement reads.
// A view checks its own relations with its owner's privileges, and a function body is checked only
// when it runs, so neither is seen: the fixture line lists each view that reads a column of
// interest.
type readerColumnProbe struct {
	role    string
	columns []string
	// denied is each relation whose SELECT the role lacks, by name, as the refusal names it.
	denied map[string]bool
}

// readerColumnProbes are one probe denied every column of interest, which tells a statement that
// reads none in one EXPLAIN, and one probe for each column, which tells which it names; columns
// is each relation of interest's columns in order, and sources each line of the package's Go
// source that holds a lateral `select *` sub-select, which tell a column named only through such
// a sub-select (onlyThroughStar).
type readerColumnProbes struct {
	every   readerColumnProbe
	each    []readerColumnProbe
	columns map[string][]string
	sources []readerSourceLine
}

// readerSourceLine is a line of Go source, where it is, and the pieces of SQL text it holds
// between the Go expressions it joins them with.
type readerSourceLine struct {
	at, text  string
	fragments []string
}

// readerGoJoin is a Go expression a line of a statement's source joins between two pieces of a
// raw string: "` + id + `" or "`+id+`".
var readerGoJoin = regexp.MustCompile("` ?\\+[^`]*\\+ ?`")

// readerSQLWords are words that can follow a relation where its alias would.
var readerSQLWords = map[string]bool{"where": true, "limit": true, "order": true, "group": true, "join": true, "left": true, "right": true,
	"inner": true, "full": true, "cross": true, "on": true, "offset": true, "for": true, "union": true, "having": true, "window": true, "fetch": true}

var readerTransactionControl = regexp.MustCompile(`(?is)^\s*(begin|start\s+transaction|commit|rollback|savepoint|release|set\s|reset\s|show\s|listen\s|notify\s|select\s+pg_notify)`)

// writeReaderStatements explains each recorded statement with its own arguments, on a connection
// of its own in a transaction it rolls back, and writes one JSON line for each distinct statement
// of each window, then one line for each window, and answers a summary.
func writeReaderStatements(t *testing.T, path string, database *store.Store, probe *readerProbe, ran []map[string]any, queued []string) string {
	t.Helper()
	ctx := testwait.Context(t)
	var searchTables []string
	rows, err := database.Pool.Query(ctx, `
		select c.relname::text from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
		 where n.nspname = 'public' and c.relkind in ('r', 'p') and not c.relispartition and a.attname = 'search'
		   and a.atttypid = 'tsvector'::regtype and not a.attisdropped order by 1`)
	if err == nil {
		searchTables, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatalf("could not reach the listing: read the tables with a search column: %v", err)
	}
	interest := []string{"issues.title_lexemes"}
	for _, table := range searchTables {
		interest = append(interest, table+".search")
	}
	slices.Sort(interest)
	var views []string
	rows, err = database.Pool.Query(ctx, `
		select distinct v.oid::regclass::text || ' reads ' || c.relname || '.' || a.attname
		  from pg_depend d
		  join pg_rewrite r on d.classid = 'pg_rewrite'::regclass and r.oid = d.objid
		  join pg_class v on v.oid = r.ev_class and v.relkind = 'v'
		  join pg_class c on d.refclassid = 'pg_class'::regclass and c.oid = d.refobjid and c.oid <> v.oid
		  join pg_attribute a on a.attrelid = c.oid and a.attnum = d.refobjsubid
		 where c.relname || '.' || a.attname = any($1) order by 1`, interest)
	if err == nil {
		views, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatalf("could not reach the listing: read the views that read a column of interest: %v", err)
	}
	columnProbes := newReaderColumnProbes(t, ctx, database, interest)
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("could not reach the listing: %v", err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Errorf("close %s: %v", path, err)
		}
	}()
	encoder := json.NewEncoder(file)
	write := func(line map[string]any) {
		if err := encoder.Encode(line); err != nil {
			t.Fatalf("could not reach the listing: write %s: %v", path, err)
		}
	}
	write(map[string]any{"kind": "fixture", "tables_with_a_search_column": searchTables, "columns_of_interest": interest,
		"views_reading_a_column_of_interest": views, "queued_before_the_second_run": queued})

	probe.mu.Lock()
	statements := slices.Clone(probe.statements)
	probe.mu.Unlock()
	type distinct struct {
		window, sql string
		marked      bool
	}
	seen := map[distinct]int{}
	explained := map[string]map[string]any{}
	windows := map[string]map[string]map[string]bool{}
	var order []distinct
	for _, statement := range statements {
		key := distinct{window: statement.window, sql: statement.sql, marked: statement.marked}
		if seen[key]++; seen[key] > 1 {
			continue
		}
		order = append(order, key)
		if _, done := explained[statement.sql]; done {
			continue
		}
		explained[statement.sql] = explainReaderStatement(ctx, database, statement, columnProbes)
	}
	for _, key := range order {
		plan := explained[key.sql]
		sum := sha256.Sum256([]byte(key.sql))
		write(map[string]any{
			"kind": "statement", "window": key.window, "marked": key.marked, "times": seen[key],
			"sql_sha256": hex.EncodeToString(sum[:]), "sql": key.sql, "explain": plan,
		})
		if !key.marked {
			continue
		}
		summary := windows[key.window]
		if summary == nil {
			summary = map[string]map[string]bool{"relations": {}, "columns": {}, "named": {}, "indexes": {}}
			windows[key.window] = summary
		}
		if reads, ok := plan["reads"].(readerPlan); ok {
			for _, relation := range reads.Relations {
				summary["relations"][relation.Relation] = true
			}
			for _, column := range reads.Columns {
				summary["columns"][column] = true
			}
			for _, named := range reads.NamedNotRead {
				summary["named"][named.Column+" through "+strings.Join(named.Through, ", ")] = true
			}
			for _, index := range reads.Indexes {
				summary["indexes"][index] = true
			}
		}
	}
	marked, unmarked := 0, 0
	for _, entry := range ran {
		window := entry["window"].(string)
		count := map[bool]int{}
		for key, times := range seen {
			if key.window == window {
				count[key.marked] += times
			}
		}
		marked += count[true]
		unmarked += count[false]
		summary := windows[window]
		keys := func(set map[string]bool) []string {
			listed := make([]string, 0, len(set))
			for key := range set {
				listed = append(listed, key)
			}
			slices.Sort(listed)
			return listed
		}
		line := map[string]any{"kind": "reader", "window": window, "group": entry["group"], "outcome": entry["outcome"],
			"statements": count[true], "unmarked_statements_beside_it": count[false]}
		if summary != nil {
			line["relations"], line["columns"], line["indexes"] = keys(summary["relations"]), keys(summary["columns"]), keys(summary["indexes"])
			line["columns_named_not_read"] = keys(summary["named"])
		}
		write(line)
	}
	return fmt.Sprintf(`{"file":%q,"readers":%d,"distinct_statements":%d,"explained":%d,"marked_statements":%d,"unmarked_statements":%d}`,
		path, len(ran), len(order), len(explained), marked, unmarked)
}

// explainReaderStatement answers the plan reading of one statement: what its plan and its column
// read find it reads, or why it has none.
func explainReaderStatement(ctx context.Context, database *store.Store, statement *readerStatement, probes readerColumnProbes) map[string]any {
	line := map[string]any{"args": readerArgs(statement.args), "batch": statement.batch}
	if statement.err != "" {
		line["statement_error"] = statement.err
	}
	if readerTransactionControl.MatchString(statement.sql) {
		line["not_explained"] = "transaction or session control"
		return line
	}
	var plan []byte
	var columns []string
	var named []readerNamedColumn
	var columnErr error
	err := pgx.BeginTxFunc(ctx, database.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local statement_timeout = '20s'`); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "explain (format json) "+statement.sql, statement.args...).Scan(&plan); err != nil {
			return err
		}
		columns, named, columnErr = probes.read(ctx, tx, statement)
		return nil
	})
	if err != nil {
		line["explain_error"] = err.Error()
		return line
	}
	reads := readerPlanOf(plan)
	reads.Columns, reads.NamedNotRead = columns, named
	if columnErr != nil {
		line["column_read_error"] = columnErr.Error()
	}
	line["reads"] = reads
	return line
}

// newReaderColumnProbes makes the database's column probes, which the test's cleanup drops, and
// holds each to its own denial before any statement is read with it: each probe is refused the
// EXPLAIN of a read of each column it is denied, and allowed one of that column's relation alone.
func newReaderColumnProbes(t *testing.T, ctx context.Context, database *store.Store, interest []string) readerColumnProbes {
	t.Helper()
	var name string
	var schemas []string
	err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&name)
	if err == nil {
		var rows pgx.Rows
		rows, err = database.Pool.Query(ctx, `select nspname::text from pg_namespace where nspname <> 'information_schema' and nspname !~ '^pg_' order by 1`)
		if err == nil {
			schemas, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
	}
	if err != nil {
		t.Fatalf("could not reach the column read: read the database and its schemas: %v", err)
	}
	// A role is the server's, not the database's: the database's name keeps each test's apart.
	sum := sha256.Sum256([]byte(name))
	prefix := "reader_probe_" + hex.EncodeToString(sum[:6]) + "_"
	probes := readerColumnProbes{every: readerColumnProbe{role: prefix + "every", columns: interest, denied: map[string]bool{}}}
	for at, column := range interest {
		probes.each = append(probes.each, readerColumnProbe{role: fmt.Sprintf("%s%d", prefix, at), columns: []string{column}, denied: map[string]bool{}})
	}
	all := append([]readerColumnProbe{probes.every}, probes.each...)
	err = pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, probe := range all {
			role := pgx.Identifier{probe.role}.Sanitize()
			statements := []string{"create role " + role + " nologin"}
			for _, schema := range schemas {
				on := pgx.Identifier{schema}.Sanitize()
				statements = append(statements, "grant usage on schema "+on+" to "+role, "grant all on all tables in schema "+on+" to "+role,
					"grant all on all sequences in schema "+on+" to "+role, "grant execute on all routines in schema "+on+" to "+role)
			}
			deny := map[string][]string{}
			for _, column := range probe.columns {
				relation, name, _ := strings.Cut(column, ".")
				deny[relation] = append(deny[relation], name)
			}
			for _, relation := range slices.Sorted(maps.Keys(deny)) {
				rows, err := tx.Query(ctx, `
					select c.relname::text, c.oid::regclass::text,
					       array(select quote_ident(a.attname) from pg_attribute a
					              where a.attrelid = c.oid and not a.attisdropped and a.attname::text <> all($2::text[]) order by a.attnum)
					  from pg_class c
					 where c.oid = $1::text::regclass or c.oid in (select relid from pg_partition_tree($1::text::regclass))`, relation, deny[relation])
				if err != nil {
					return err
				}
				type part struct {
					name, qualified string
					kept            []string
				}
				parts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (part, error) {
					var p part
					return p, row.Scan(&p.name, &p.qualified, &p.kept)
				})
				if err != nil {
					return err
				}
				for _, p := range parts {
					probe.denied[p.name] = true
					statements = append(statements, "revoke select on "+p.qualified+" from "+role,
						"grant select ("+strings.Join(p.kept, ", ")+") on "+p.qualified+" to "+role)
				}
			}
			for _, statement := range statements {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return fmt.Errorf("%s: %w", statement, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("could not reach the column read: make its roles: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		for _, probe := range all {
			for _, statement := range []string{"drop owned by ", "drop role "} {
				if _, err := database.Pool.Exec(ctx, statement+pgx.Identifier{probe.role}.Sanitize()); err != nil {
					t.Errorf("%s%s: %v", statement, probe.role, err)
				}
			}
		}
	})
	err = pgx.BeginTxFunc(ctx, database.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		for _, probe := range all {
			for _, column := range interest {
				relation, name, _ := strings.Cut(column, ".")
				read := &readerStatement{sql: "select " + pgx.Identifier{name}.Sanitize() + " from " + pgx.Identifier{relation}.Sanitize()}
				alone := &readerStatement{sql: "select count(*) from " + pgx.Identifier{relation}.Sanitize()}
				refused, err := probe.refuses(ctx, tx, read)
				if err != nil {
					return err
				}
				if want := slices.Contains(probe.columns, column); refused != want {
					return fmt.Errorf("%s, denied %v, is refused %q: %t", probe.role, probe.columns, read.sql, refused)
				}
				if refused, err = probe.refuses(ctx, tx, alone); err != nil || refused {
					return fmt.Errorf("%s, denied %v, is refused %q: %t (%v)", probe.role, probe.columns, alone.sql, refused, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("could not reach the column read: a probe does not hold to its denial: %v", err)
	}
	probes.columns = map[string][]string{}
	for _, column := range interest {
		relation, _, _ := strings.Cut(column, ".")
		if _, done := probes.columns[relation]; done {
			continue
		}
		rows, err := database.Pool.Query(ctx, `select a.attname::text from pg_attribute a
			 where a.attrelid = $1::text::regclass and a.attnum > 0 and not a.attisdropped order by a.attnum`, relation)
		if err == nil {
			probes.columns[relation], err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			t.Fatalf("could not reach the column read: read the columns of %s: %v", relation, err)
		}
	}
	// go test runs the binary in the package's directory: the head's api package.
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("could not reach the column read: list the package's source: %v", err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("could not reach the column read: %v", err)
		}
		for at, line := range strings.Split(string(source), "\n") {
			if !strings.Contains(line, "lateral (select * from ") {
				continue
			}
			text := strings.TrimPrefix(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(line), ","), "`"), "`")
			var fragments []string
			for _, piece := range readerGoJoin.Split(text, -1) {
				if piece = strings.TrimSpace(piece); piece != "" {
					fragments = append(fragments, piece)
				}
			}
			probes.sources = append(probes.sources, readerSourceLine{at: fmt.Sprintf("api/%s:%d", file, at+1), text: text, fragments: fragments})
		}
	}
	return probes
}

// read answers, in tx, the columns of interest statement reads and those it names without
// reading them: none where the probe denied them all is allowed its EXPLAIN, else each whose own
// probe is refused it, apart as onlyThroughStar tells them.
func (p readerColumnProbes) read(ctx context.Context, tx pgx.Tx, statement *readerStatement) ([]string, []readerNamedColumn, error) {
	columns, named := []string{}, []readerNamedColumn{}
	refused, err := p.every.refuses(ctx, tx, statement)
	if err != nil || !refused {
		return columns, named, err
	}
	for _, probe := range p.each {
		refused, err := probe.refuses(ctx, tx, statement)
		if err != nil {
			return columns, named, err
		}
		if !refused {
			continue
		}
		through, only, err := p.onlyThroughStar(ctx, tx, probe, statement)
		if err != nil {
			return columns, named, err
		}
		if only {
			named = append(named, readerNamedColumn{Column: probe.columns[0], Through: through})
		} else {
			columns = append(columns, probe.columns[0])
		}
	}
	if len(columns)+len(named) == 0 {
		return columns, named, fmt.Errorf("%s is refused it and no probe of one column is", p.every.role)
	}
	return columns, named, nil
}

// onlyThroughStar reports whether statement names probe's column only through `select *` of
// lateral sub-selects of the column's relation whose column no other part of the statement reads:
// with each such star written out as the relation's other columns, the statement's EXPLAIN under
// probe's role is neither refused nor told the column is missing. It cannot see a use of the
// sub-select's whole row outside it (k.* or row_to_json(k)), which reads the column too. through
// is each line of the package's source that holds one of those sub-selects of the statement.
func (p readerColumnProbes) onlyThroughStar(ctx context.Context, tx pgx.Tx, probe readerColumnProbe, statement *readerStatement) ([]string, bool, error) {
	relation, name, _ := strings.Cut(probe.columns[0], ".")
	star := regexp.MustCompile(`(?i)(lateral\s*\(\s*select\s+)\*(\s+from\s+(?:public\.)?` + regexp.QuoteMeta(relation) + `\s+(?:as\s+)?)([a-z_][a-z0-9_]*)\b`)
	matches := star.FindAllStringSubmatchIndex(statement.sql, -1)
	if len(matches) == 0 {
		return nil, false, nil
	}
	var written strings.Builder
	var heads []string
	last := 0
	for _, m := range matches {
		alias := strings.ToLower(statement.sql[m[6]:m[7]])
		if readerSQLWords[alias] {
			return nil, false, nil
		}
		var listed []string
		for _, column := range p.columns[relation] {
			if column != name {
				listed = append(listed, pgx.Identifier{alias, column}.Sanitize())
			}
		}
		written.WriteString(statement.sql[last:m[3]])
		written.WriteString(strings.Join(listed, ", "))
		last = m[3] + 1
		heads = append(heads, "(select * from "+relation+" "+alias+" ")
	}
	written.WriteString(statement.sql[last:])
	refused, err := probe.refuses(ctx, tx, &readerStatement{sql: written.String(), args: statement.args})
	var missing *pgconn.PgError
	if errors.As(err, &missing) && missing.Code == "42703" {
		return nil, false, nil
	}
	if err != nil || refused {
		return nil, false, err
	}
	through := []string{}
	for _, line := range p.sources {
		if slices.ContainsFunc(heads, func(head string) bool { return strings.Contains(line.text, head) }) &&
			!slices.ContainsFunc(line.fragments, func(fragment string) bool { return !strings.Contains(statement.sql, fragment) }) {
			through = append(through, line.at)
		}
	}
	return through, true, nil
}

// refuses reports whether p's role is refused a plain EXPLAIN of statement for want of SELECT on
// a relation it is denied a column of; any other failure is the read's own.
func (p readerColumnProbe) refuses(ctx context.Context, tx pgx.Tx, statement *readerStatement) (bool, error) {
	as, err := tx.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = as.Rollback(ctx) }()
	if _, err := as.Exec(ctx, "set local role "+pgx.Identifier{p.role}.Sanitize()); err != nil {
		return false, fmt.Errorf("set role %s: %w", p.role, err)
	}
	_, err = as.Exec(ctx, "explain (format json) "+statement.sql, statement.args...)
	var refusal *pgconn.PgError
	if errors.As(err, &refusal) && refusal.Code == "42501" {
		if relation, ok := strings.CutPrefix(refusal.Message, "permission denied for table "); ok && p.denied[relation] {
			return true, nil
		}
	}
	if err != nil {
		return false, fmt.Errorf("explain as %s: %w", p.role, err)
	}
	return false, nil
}

func readerArgs(args []any) []string {
	shown := make([]string, len(args))
	for at, arg := range args {
		text := fmt.Sprintf("%v", arg)
		if len(text) > 160 {
			text = text[:160] + "…"
		}
		shown[at] = text
	}
	return shown
}

// readerPlanOf reads an EXPLAIN (FORMAT JSON) plan: each scanned relation under its alias, each
// index and each function scan.
func readerPlanOf(raw []byte) readerPlan {
	var plans []map[string]any
	if err := json.Unmarshal(raw, &plans); err != nil {
		return readerPlan{Functions: []string{"unreadable plan: " + err.Error()}}
	}
	reads := readerPlan{Relations: []readerRelation{}, Indexes: []string{}, Functions: []string{}}
	var walk func(node any)
	walk = func(node any) {
		value, ok := node.(map[string]any)
		if !ok {
			return
		}
		if relation, ok := value["Relation Name"].(string); ok {
			alias, _ := value["Alias"].(string)
			reads.Relations = append(reads.Relations, readerRelation{Relation: relation, Alias: alias})
		}
		if index, ok := value["Index Name"].(string); ok {
			reads.Indexes = append(reads.Indexes, index)
		}
		if function, ok := value["Function Name"].(string); ok {
			reads.Functions = append(reads.Functions, function)
		}
		if children, ok := value["Plans"].([]any); ok {
			for _, child := range children {
				walk(child)
			}
		}
	}
	for _, plan := range plans {
		walk(plan["Plan"])
	}
	for _, list := range []*[]string{&reads.Indexes, &reads.Functions} {
		slices.Sort(*list)
		*list = slices.Compact(*list)
	}
	slices.SortFunc(reads.Relations, func(a, b readerRelation) int {
		return strings.Compare(a.Relation+" "+a.Alias, b.Relation+" "+b.Alias)
	})
	reads.Relations = slices.Compact(reads.Relations)
	return reads
}
