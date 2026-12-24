package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
// each relation, index and column of interest that its plan (EXPLAIN (VERBOSE, FORMAT JSON) with
// its own arguments) reads: present search on each route and in each statement form, the
// related-item check on each route, the near-copy gate, the related terms as each picker picks
// them, each run again while a change of each kind waits in search_items_queue; apart from them,
// the related-terms refresh, a pass of it and of its leased loop; and the worker's drain, whose
// statements are searchItemSources'. It fails only where a reader cannot be reached; what each
// statement reads is read from the lines.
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
	w := &hiddenRowsWorld{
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
func keywordReaderCalls(t *testing.T, w *hiddenRowsWorld, viewers map[string]model.Viewer) []readerCall {
	t.Helper()
	query := url.QueryEscape(hiddenRowsQuery)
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
			hits, err := w.served.goingSearch(searchorigin.ForAnswerRun(asking), "HOME",
				model.Actor{Kind: "user", ID: hiddenRowsReader}, model.BrowserActor(hiddenRowsReader))(ctx, hiddenRowsQuery)
			return fmt.Sprintf("%d hits, error %v", len(hits), err)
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
			answer := w.served.duplicateGate(ctx, reader, viewers[hiddenRowsReader], "HOME", title, spec, nil)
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

// readerPlan is what one statement's plan reads.
type readerPlan struct {
	Relations []readerRelation `json:"relations"`
	Indexes   []string         `json:"indexes"`
	Functions []string         `json:"functions"`
	// Columns are the columns of interest the plan's expressions name: each per-table search
	// column, issues.title_lexemes, document_search.search and search_items.search.
	Columns []string `json:"columns"`
}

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
	write(map[string]any{"kind": "fixture", "tables_with_a_search_column": searchTables, "queued_before_the_second_run": queued})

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
		explained[statement.sql] = explainReaderStatement(ctx, database, statement, searchTables)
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
			summary = map[string]map[string]bool{"relations": {}, "columns": {}, "indexes": {}}
			windows[key.window] = summary
		}
		if reads, ok := plan["reads"].(readerPlan); ok {
			for _, relation := range reads.Relations {
				summary["relations"][relation.Relation] = true
			}
			for _, column := range reads.Columns {
				summary["columns"][column] = true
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
		}
		write(line)
	}
	return fmt.Sprintf(`{"file":%q,"readers":%d,"distinct_statements":%d,"explained":%d,"marked_statements":%d,"unmarked_statements":%d}`,
		path, len(ran), len(order), len(explained), marked, unmarked)
}

// explainReaderStatement answers the plan reading of one statement: what its plan reads, or why it
// has none.
func explainReaderStatement(ctx context.Context, database *store.Store, statement *readerStatement, searchTables []string) map[string]any {
	line := map[string]any{"args": readerArgs(statement.args), "batch": statement.batch}
	if statement.err != "" {
		line["statement_error"] = statement.err
	}
	if readerTransactionControl.MatchString(statement.sql) {
		line["not_explained"] = "transaction or session control"
		return line
	}
	var plan []byte
	err := pgx.BeginTxFunc(ctx, database.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local statement_timeout = '20s'`); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "explain (verbose, format json) "+statement.sql, statement.args...).Scan(&plan)
	})
	if err != nil {
		line["explain_error"] = err.Error()
		return line
	}
	line["reads"] = readerPlanOf(plan, searchTables)
	return line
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

// readerPlanOf reads an EXPLAIN (VERBOSE, FORMAT JSON) plan: each scanned relation under its alias,
// each index, each function scan, and each column of interest the plan names: in the expressions
// of the node that scans the column's relation, where VERBOSE may leave a column of a statement's
// only relation unqualified, and anywhere under the relation's alias, which EXPLAIN gives each
// relation of the statement apart.
func readerPlanOf(raw []byte, searchTables []string) readerPlan {
	var plans []map[string]any
	if err := json.Unmarshal(raw, &plans); err != nil {
		return readerPlan{Functions: []string{"unreadable plan: " + err.Error()}}
	}
	interest := map[string][]string{"issues": {"title_lexemes"}}
	for _, table := range searchTables {
		interest[table] = append(interest[table], "search")
	}
	reads := readerPlan{Relations: []readerRelation{}, Indexes: []string{}, Functions: []string{}, Columns: []string{}}
	var nodeTexts func(node any) []string
	nodeTexts = func(node any) []string {
		switch value := node.(type) {
		case map[string]any:
			var found []string
			for key, child := range value {
				if key != "Plans" {
					found = append(found, nodeTexts(child)...)
				}
			}
			return found
		case []any:
			var found []string
			for _, child := range value {
				found = append(found, nodeTexts(child)...)
			}
			return found
		case string:
			return []string{value}
		}
		return nil
	}
	var texts []string
	var walk func(node any)
	walk = func(node any) {
		value, ok := node.(map[string]any)
		if !ok {
			return
		}
		own := nodeTexts(value)
		texts = append(texts, own...)
		if relation, ok := value["Relation Name"].(string); ok {
			alias, _ := value["Alias"].(string)
			reads.Relations = append(reads.Relations, readerRelation{Relation: relation, Alias: alias})
			for _, column := range interest[relation] {
				bare := regexp.MustCompile(`(^|[^A-Za-z0-9_.'"])` + column + `\b`)
				for _, text := range own {
					if bare.MatchString(text) && text != relation && text != alias {
						reads.Columns = append(reads.Columns, relation+"."+column)
						break
					}
				}
			}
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
	joined := strings.Join(texts, "\n")
	for _, relation := range reads.Relations {
		for _, column := range interest[relation.Relation] {
			if relation.Alias == "" {
				continue
			}
			named := regexp.MustCompile(`(^|[^A-Za-z0-9_."])` + regexp.QuoteMeta(relation.Alias) + `\.` + column + `\b`)
			if named.MatchString(joined) {
				reads.Columns = append(reads.Columns, relation.Relation+"."+column)
			}
		}
	}
	for _, list := range []*[]string{&reads.Indexes, &reads.Functions, &reads.Columns} {
		slices.Sort(*list)
		*list = slices.Compact(*list)
	}
	slices.SortFunc(reads.Relations, func(a, b readerRelation) int {
		return strings.Compare(a.Relation+" "+a.Alias, b.Relation+" "+b.Alias)
	})
	reads.Relations = slices.Compact(reads.Relations)
	return reads
}
