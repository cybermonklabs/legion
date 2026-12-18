package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// TestTheIssueCreateLabelsEachStatementByItsQueueingModule: one POST /api/v1/issues queues
// graphstore's node writes and api's own insert into one batch that api sends (store.RunWrite),
// and each statement is named by the module that queued it: graphstore's under graphstore's
// queueNodes, api's under api.
func TestTheIssueCreateLabelsEachStatementByItsQueueingModule(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "OWNED")
	awaitSettledDocuments(t, database)
	registry := metrics.New()
	database.Pool.ObserveStatements(registry)

	before := statementObservations(t, registry)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OWNED", "title": "Labelled by who queued each statement",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	gained := observedSince(before, statementObservations(t, registry))
	var queuedNodes, api int64
	for name, count := range gained {
		switch {
		case name.module == "graphstore" && name.function() == "queueNodes":
			queuedNodes += count
		case name.module == "api":
			api += count
		}
	}
	if queuedNodes == 0 {
		t.Errorf("no observation under graphstore's queueNodes, which queues the issue's nodes into the create's batch (all=%v)", gained)
	}
	if api == 0 {
		t.Errorf("no observation under module api, which queues the issue's own insert (all=%v)", gained)
	}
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

// TestStatementNamesDoNotGrowWithTheData: the issue read, an issue list, a search with filters and
// an issue create, run over 3 issues and again over 300 issues with other values, name the same set
// of statements, since no value of the data reaches a statement's name. Both arms write the same
// words, and the create's title shares none with the issues, so the related-item check takes the
// same path in each (its keyword query runs only for a word some other item holds); the names are
// read once the server is quiet, so a write's settlement lands in both.
func TestStatementNamesDoNotGrowWithTheData(t *testing.T) {
	t.Parallel()
	namesOver := func(t *testing.T, project string, issues int) []statementName {
		t.Helper()
		handler, database, _ := newTestServer(t, testServerOptions{})
		createReferenceAPIProject(t, handler, project)
		var keys []string
		for index := range issues {
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": project, "title": fmt.Sprintf("Shape number %d holds the word grown", index), "force": true,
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
			{http.MethodGet, "/api/v1/issues?project=" + project, nil, http.StatusOK},
			{http.MethodGet, "/api/v1/search?q=grown&kind=issue&project=" + project, nil, http.StatusOK},
			{http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": "Quokka zephyr lantern", "force": true}, http.StatusCreated},
		} {
			response := dispatchRequest(t, handler, request.method, request.path, request.body, "alice")
			if response.Code != request.status {
				t.Fatalf("%s %s = %d: %s", request.method, request.path, response.Code, response.Body.String())
			}
		}
		awaitSettledDocuments(t, database)
		names := statementNamesOf(observedSince(before, statementObservations(t, registry)))
		slices.SortFunc(names, func(a, b statementName) int {
			return strings.Compare(a.module+" "+a.statement, b.module+" "+b.statement)
		})
		return names
	}
	few := namesOver(t, "FEW", 3)
	many := namesOver(t, "MANY", 300)
	if !slices.Equal(few, many) {
		t.Errorf("the reads over 3 issues named %d statements, over 300 issues %d:\n3:   %v\n300: %v", len(few), len(many), few, many)
	}
}
