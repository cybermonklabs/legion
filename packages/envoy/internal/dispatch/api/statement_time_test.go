package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// statementName is one series of store.StatementDurationMetric: its module and statement labels.
type statementName struct {
	module    string
	statement string
}

// function is the statement label's function, the part before its fingerprint.
func (n statementName) function() string {
	function, _, _ := strings.Cut(n.statement, "/")
	return function
}

// statementObservations is the count of each series of store.StatementDurationMetric registry
// holds.
func statementObservations(t *testing.T, registry *metrics.Registry) map[statementName]int64 {
	t.Helper()
	counts := map[statementName]int64{}
	for line := range strings.SplitSeq(string(registry.Text(store.StatementDurationMetric)), "\n") {
		rest, ok := strings.CutPrefix(line, store.StatementDurationMetric+"_count{")
		if !ok {
			continue
		}
		labels, value, ok := strings.Cut(rest, "} ")
		if !ok {
			t.Fatalf("read %q", line)
		}
		var name statementName
		for pair := range strings.SplitSeq(labels, ",") {
			key, quoted, _ := strings.Cut(pair, "=")
			unquoted, err := strconv.Unquote(quoted)
			if err != nil {
				t.Fatalf("read the labels of %q: %v", line, err)
			}
			switch key {
			case "module":
				name.module = unquoted
			case "statement":
				name.statement = unquoted
			}
		}
		count, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("read the count of %q: %v", line, err)
		}
		counts[name] = count
	}
	return counts
}

// observedSince is each series that gained observations from before to after, with how many.
func observedSince(before, after map[statementName]int64) map[statementName]int64 {
	gained := map[statementName]int64{}
	for name, count := range after {
		if diff := count - before[name]; diff > 0 {
			gained[name] = diff
		}
	}
	return gained
}

func helperStatement(module, function, sql string) statementName {
	return statementName{module: module, statement: function + "/" + store.StatementFingerprint(sql)}
}

// TestStatementTimerNamesEachStatementOfAHelper sends two distinct queries through one helper that
// takes its caller's SQL, (*server).readEventRows: each is a series of its own under the helper,
// and the same query sent again adds to its own series.
func TestStatementTimerNamesEachStatementOfAHelper(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)
	ctx := context.Background()
	who := model.Actor{Kind: "user", ID: "alice"}
	byID := eventSelect + ` where e.id > $1 and e.id <= $2 order by e.id asc limit $3`
	byIssue := eventSelect + ` where e.issue_key = $1 order by e.seq asc limit $2`
	if store.StatementFingerprint(byID) == store.StatementFingerprint(byIssue) {
		t.Fatal("the two reads share a fingerprint")
	}

	before := statementObservations(t, registry)
	for _, read := range []func() error{
		func() error { _, err := served.readEventRows(ctx, who, byID, 0, 10, 5); return err },
		func() error { _, err := served.readEventRows(ctx, who, byIssue, "NONE-1", 5); return err },
		func() error { _, err := served.readEventRows(ctx, who, byID, 10, 20, 5); return err },
	} {
		if err := read(); err != nil {
			t.Fatal(err)
		}
	}
	gained := observedSince(before, statementObservations(t, registry))
	for name, want := range map[statementName]int64{
		helperStatement("api", "(*server).readEventRows", byID):    2,
		helperStatement("api", "(*server).readEventRows", byIssue): 1,
	} {
		if gained[name] != want {
			t.Errorf("observations of %+v = %d, want %d (all=%v)", name, gained[name], want, gained)
		}
	}
}

// TestStatementTimerTimesAMultiStatementTextOnce: a text of several statements sent in one Exec is
// one query, timed once under the fingerprint of the whole text. The search's settings joined at
// the present give one observation; the same settings at a cut, sent one Exec each, give one each;
// a migration of two statements run by the migration runner gives one.
func TestStatementTimerTimesAMultiStatementTextOnce(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)
	ctx := context.Background()
	scan := []string{`set local enable_seqscan = off`, `set local work_mem = '8MB'`}
	settings := searchScanSettings(scan, 5*time.Second)
	joined := strings.Join(settings, "; ")
	owned := func(sql string) statementName {
		return helperStatement("api", "(*server).beginSearchScan", sql)
	}

	t.Run("the settings joined at the present", func(t *testing.T) {
		before := statementObservations(t, registry)
		tx, err := served.beginSearchScan(ctx, scan, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_ = tx.Rollback(ctx)
		gained := observedSince(before, statementObservations(t, registry))
		if gained[owned(joined)] != 1 {
			t.Errorf("observations of the joined settings = %d, want 1 (all=%v)", gained[owned(joined)], gained)
		}
		for _, setting := range settings {
			if gained[owned(setting)] != 0 {
				t.Errorf("setting %q observed on its own %d times at the present", setting, gained[owned(setting)])
			}
		}
	})

	t.Run("the settings one by one at a cut", func(t *testing.T) {
		cut, err := asof.ParseCut(time.Now().UTC().Format(time.RFC3339Nano))
		if err != nil {
			t.Fatal(err)
		}
		before := statementObservations(t, registry)
		tx, err := served.beginSearchScan(asof.WithCut(ctx, cut), scan, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_ = tx.Rollback(ctx)
		gained := observedSince(before, statementObservations(t, registry))
		for _, setting := range settings {
			if gained[owned(setting)] != 1 {
				t.Errorf("observations of setting %q at a cut = %d, want 1 (all=%v)", setting, gained[owned(setting)], gained)
			}
		}
		if gained[owned(joined)] != 0 {
			t.Errorf("the joined settings observed %d times at a cut", gained[owned(joined)])
		}
	})

	t.Run("a migration of two statements", func(t *testing.T) {
		migration := pgmigrate.Migration{Name: "0001_two_statements.up.sql", SQL: "create table owners_two_a (x int);\ncreate table owners_two_b (y int);\n"}
		before := statementObservations(t, registry)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := pgmigrate.Exec(ctx, tx, migration, nil); err != nil {
			t.Fatal(err)
		}
		fingerprint := "/" + store.StatementFingerprint(migration.SQL)
		var observed int64
		for name, count := range observedSince(before, statementObservations(t, registry)) {
			if strings.HasSuffix(name.statement, fingerprint) {
				if name.module != "internal/pgmigrate" {
					t.Errorf("the migration's text is observed under %+v, want module internal/pgmigrate", name)
				}
				observed += count
			}
		}
		if observed != 1 {
			t.Errorf("observations of the migration's text = %d, want 1", observed)
		}
	})
}

// TestTheIssueReadObservesEachOfItsStatements: one GET /api/v1/issues/{key} of an issue holding one
// of everything the read answers adds one observation for each statement the read sends, as many
// as its access line's db_calls, each named by the module and function that queued or sent it:
// the queued reads of other packages under their queueing functions, and none under the store's
// wrappers (which pass on their caller's SQL) or an unknown owner. A store function that owns its
// own SQL, such as the person record the request names (store.PgPeopleStore), is named so.
func TestTheIssueReadObservesEachOfItsStatements(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	handler, database, _ := newTestServer(t, testServerOptions{logger: logger})
	fixture := buildFullIssueRead(t, handler)
	awaitSettledDocuments(t, database)
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)

	lines := len(accessLines(t, logged))
	before := statementObservations(t, registry)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+fixture.key, nil, "alice")
	gained := observedSince(before, statementObservations(t, registry))
	if response.Code != http.StatusOK {
		t.Fatalf("read the issue: status=%d body=%s", response.Code, response.Body.String())
	}
	read := accessLines(t, logged)[lines:]
	if len(read) != 1 {
		t.Fatalf("the read wrote %d access lines:\n%s", len(read), strings.Join(read, "\n"))
	}
	calls := accesslogtest.Timings(t, read[0])[1]
	var observed int64
	for name, count := range gained {
		observed += count
		if name.module == "unknown" || name.module == "store" && storeWrapper(name.function()) {
			t.Errorf("%d observations under %+v, which owns none of the read's statements", count, name)
		}
	}
	if observed != calls {
		t.Errorf("the read added %d observations, its access line counts %d statements (db_calls); observed %v", observed, calls, gained)
	}
	for _, queued := range []statementName{
		{module: "events", statement: "QueueOpenedEventIDs"},
		{module: "refs", statement: "QueueAskPartIDs"},
		{module: "refs", statement: "QueueBacklinkCounts"},
	} {
		found := false
		for name := range gained {
			found = found || name.module == queued.module && name.function() == queued.statement
		}
		if !found {
			t.Errorf("no observation under %s's %s, which queues into the read's batch (all=%v)", queued.module, queued.statement, gained)
		}
	}
}

// storeWrapper reports whether function is one of the store's wrappers, whose methods and free
// functions pass on their caller's SQL or batch and so own no statement.
func storeWrapper(function string) bool {
	for _, receiver := range []string{"(*Pool).", "(*cutTx).", "(cutRow).", "(*cutBatchResults).", "(*trackedTx).", "(*trackedRows).", "(*WriteBatch).", "(*Batch).", "(Queued)."} {
		if strings.HasPrefix(function, receiver) {
			return true
		}
	}
	return slices.Contains([]string{"queryAtCut", "queryRowAtCut", "execAtCut", "sendBatchAtCut", "bindBatch", "endRead", "QueueExec", "RunWrite"}, function)
}

// TestTheIssueCreateLabelsEachStatementByItsQueueingModule: one POST /api/v1/issues sends one
// batch (store.RunWrite) holding graphstore's write of the issue's nodes (graphstore.QueueNodes)
// and api's own insert of the issue's row, and each statement of that batch is named by the
// module that queued it, not by the api function that sends the batch: api's insert once under
// (*server).createIssueFrom, and each of graphstore's under graphstore and under no function of
// api. The batch's statements are read off the pool beside the timer that names them
// (queuedBatches), so a statement graphstore adds to its write is checked too.
func TestTheIssueCreateLabelsEachStatementByItsQueueingModule(t *testing.T) {
	t.Parallel()
	batches := &queuedBatches{}
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, batches)
	})
	handler, _, _ := newTestServer(t, testServerOptions{store: database})
	createReferenceAPIProject(t, handler, "OWNED")
	awaitSettledDocuments(t, database)
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)

	batches.take()
	before := statementObservations(t, registry)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OWNED", "title": "Labelled by who queued each statement",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	gained := observedSince(before, statementObservations(t, registry))
	const issueInsert = `insert into issues (key, project_key, number, title, parent_key, created_by, labels, priority, rank, assignee, repo, due_date)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`
	insertFingerprint := store.StatementFingerprint(issueInsert)
	var queued []string
	for _, batch := range batches.take() {
		if slices.ContainsFunc(batch, func(sql string) bool { return store.StatementFingerprint(sql) == insertFingerprint }) {
			if queued != nil {
				t.Fatalf("two batches of the create hold the issue's insert:\n%q\n%q", queued, batch)
			}
			queued = batch
		}
	}
	if len(queued) < 2 {
		t.Fatalf("the create sent no batch holding the issue's insert and graphstore's node write, only %q", queued)
	}
	if got := gained[helperStatement("api", "(*server).createIssueFrom", issueInsert)]; got != 1 {
		t.Errorf("observations of the issue's insert under api's (*server).createIssueFrom = %d, want 1 (all=%v)", got, gained)
	}
	for _, sql := range queued {
		fingerprint := store.StatementFingerprint(sql)
		if fingerprint == insertFingerprint {
			continue
		}
		var underGraphstore bool
		for name := range gained {
			if !strings.HasSuffix(name.statement, "/"+fingerprint) {
				continue
			}
			underGraphstore = underGraphstore || name.module == "graphstore"
			if name.module == "api" {
				t.Errorf("graphstore's statement %q of the create's batch is named %+v, the function that sends the batch", sql, name)
			}
		}
		if !underGraphstore {
			t.Errorf("graphstore's statement %q of the create's batch is named under no function of graphstore (all=%v)", sql, gained)
		}
	}
}

// queuedBatches records the statements of each batch the pool it traces sends, in the order they
// were queued (pgx.BatchTracer).
type queuedBatches struct {
	mu      sync.Mutex
	batches [][]string
}

func (q *queuedBatches) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (q *queuedBatches) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (q *queuedBatches) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := make([]string, len(data.Batch.QueuedQueries))
	for index, query := range data.Batch.QueuedQueries {
		statements[index] = query.SQL
	}
	q.mu.Lock()
	q.batches = append(q.batches, statements)
	q.mu.Unlock()
	return ctx
}

func (q *queuedBatches) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (q *queuedBatches) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// take answers the batches q has recorded since the last take, and starts again.
func (q *queuedBatches) take() [][]string {
	q.mu.Lock()
	defer q.mu.Unlock()
	taken := q.batches
	q.batches = nil
	return taken
}

// TestEveryDeferredRouteStatementKeepsItsQueueingOwner holds api's rows of
// TestEveryDeferredStatementKeepsItsQueueingOwner (package store): a route's step queued through
// (*Ledger).Queue that calls another package's queueing function is that function's (openAsk's
// step calling graphstore.QueueNodes, under graphstore's queueNodes), and a route's SQL queued
// through queueExec is the route's ((*server).openAsk), which the walk reaches past queueExec and
// its closure through the owner the ledger saved; and events.QueueOpenedEventIDs is named by its
// own function in the issue read at the present and at a cut, where the cut path sends each
// statement of the batch on its own.
func TestEveryDeferredRouteStatementKeepsItsQueueingOwner(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "ROUTE", "Asks deferred by the route")
	awaitSettledDocuments(t, database)
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)

	t.Run("an ask's steps", func(t *testing.T) {
		before := statementObservations(t, registry)
		createIssueAsk(t, handler, issue, "Which owner names this statement?")
		gained := observedSince(before, statementObservations(t, registry))
		insert := helperStatement("api", "(*server).openAsk", `insert into asks (id, issue_key, artifact_id, author, question, options, multiple, urgency, anchor, kind, created_at, node_kind, node_address, asked_of)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`)
		if gained[insert] != 1 {
			t.Errorf("observations of the ask's insert under (*server).openAsk = %d, want 1 (all=%v)", gained[insert], gained)
		}
		if !slices.ContainsFunc(statementNamesOf(gained), func(name statementName) bool {
			return name.module == "graphstore" && name.function() == "queueNodes"
		}) {
			t.Errorf("no observation under graphstore's queueNodes for the ask's node (all=%v)", gained)
		}
	})

	for _, at := range []string{"", "?as_of=" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))} {
		t.Run(fmt.Sprintf("the issue read%s", at), func(t *testing.T) {
			before := statementObservations(t, registry)
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+at, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read the issue: status=%d body=%s", response.Code, response.Body.String())
			}
			if !slices.ContainsFunc(statementNamesOf(observedSince(before, statementObservations(t, registry))), func(name statementName) bool {
				return name.module == "events" && name.function() == "QueueOpenedEventIDs"
			}) {
				t.Errorf("no observation under events' QueueOpenedEventIDs")
			}
		})
	}
}

func statementNamesOf(gained map[statementName]int64) []statementName {
	names := make([]statementName, 0, len(gained))
	for name := range gained {
		names = append(names, name)
	}
	return names
}

// TestStatementNamesDoNotGrowWithTheData: each row runs a path over a few rows of the data and again
// over many with other values, and both name the same set of statements, since no value of the data
// reaches a statement's name. The names are read once the server is quiet, so a write's settlement
// lands in both.
func TestStatementNamesDoNotGrowWithTheData(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		few, many int
		namesOver func(t *testing.T, arm string, size int) []statementName
	}{
		{"the issue read, list, search and create over issues", 3, 300, issueRouteStatementNames},
		{"the meaning vector pass over new projects", 1, 5, meaningVectorPassStatementNames},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			few := row.namesOver(t, "FEW", row.few)
			many := row.namesOver(t, "MANY", row.many)
			for _, names := range [][]statementName{few, many} {
				slices.SortFunc(names, func(a, b statementName) int {
					return strings.Compare(a.module+" "+a.statement, b.module+" "+b.statement)
				})
			}
			if !slices.Equal(few, many) {
				t.Errorf("over %d the path named %d statements, over %d %d:\n%d: %v\n%d: %v",
					row.few, len(few), row.many, len(many), row.few, few, row.many, many)
			}
		})
	}
}

// issueRouteStatementNames is the statements the issue read, an issue list, a search with filters
// and an issue create name over that many issues of the project arm. Every arm writes the same
// words, and the create's title shares none with the issues, so the related-item check takes the
// same path in each (its keyword query runs only for a word some other item holds).
func issueRouteStatementNames(t *testing.T, arm string, issues int) []statementName {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, arm)
	var keys []string
	for index := range issues {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": arm, "title": fmt.Sprintf("Shape number %d holds the word grown", index), "force": true,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create issue %d: status=%d body=%s", index, created.Code, created.Body.String())
		}
		keys = append(keys, decodeBody[model.Issue](t, created).Key)
	}
	awaitSettledDocuments(t, database)
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)
	before := statementObservations(t, registry)
	for _, request := range []struct {
		method, path string
		body         any
		status       int
	}{
		{http.MethodGet, "/api/v1/issues/" + keys[len(keys)-1], nil, http.StatusOK},
		{http.MethodGet, "/api/v1/issues?project=" + arm, nil, http.StatusOK},
		{http.MethodGet, "/api/v1/search?q=grown&kind=issue&project=" + arm, nil, http.StatusOK},
		{http.MethodPost, "/api/v1/issues", map[string]any{"project": arm, "title": "Quokka zephyr lantern", "force": true}, http.StatusCreated},
	} {
		response := dispatchRequest(t, handler, request.method, request.path, request.body, "alice")
		if response.Code != request.status {
			t.Fatalf("%s %s = %d: %s", request.method, request.path, response.Code, response.Body.String())
		}
	}
	awaitSettledDocuments(t, database)
	return statementNamesOf(observedSince(before, statementObservations(t, registry)))
}

// meaningVectorPassStatementNames is the statements that one pass of a serving process's meaning
// vector loop (RunMeaningVectorIndexBuild) names over that many new projects: it makes each one's
// partition and the partition's index, under names it builds from the project's key.
func meaningVectorPassStatementNames(t *testing.T, arm string, projects int) []statementName {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	keys := make([]string, projects)
	for index := range keys {
		keys[index] = arm + string(rune('A'+index))
		createReferenceAPIProject(t, handler, keys[index])
	}
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test backup'`); err != nil {
		t.Fatal(err)
	}
	awaitSettledDocuments(t, database)
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)
	before := statementObservations(t, registry)
	runMeaningVectorIndexPass(ctx, database)
	names := statementNamesOf(observedSince(before, statementObservations(t, registry)))
	for _, key := range keys {
		var valid bool
		if err := database.Pool.QueryRow(ctx, `select coalesce((select indisvalid and indisready and indislive from pg_index
			where indexrelid = to_regclass('public.' || public.meaning_vectors_partition_name($1) || '_hnsw')), false)`, key).Scan(&valid); err != nil || !valid {
			t.Fatalf("the pass left project %s's partition without a valid index: valid=%t error=%v", key, valid, err)
		}
	}
	return names
}
