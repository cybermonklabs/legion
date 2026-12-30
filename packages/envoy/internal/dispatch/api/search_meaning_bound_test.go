package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// A hybrid search must keep keyword hits of kinds excluded only from its meaning arms.
func TestPresentHybridKeepsCommentAndDocumentKeywordHits(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	corpus := seedKindSearchCorpus(t, handler, "HYBRID", "Astrolabe survey")
	processAllPending(t, database, embedder)
	target := "/api/v1/search/results?q=astrolabe&kind=issue&kind=comment&kind=document"
	answer := searchUnindexedKinds(t, handler, target)
	for kind, id := range map[string]string{
		"issue": corpus.issueKey, "comment": corpus.commentID, "document": corpus.primaryArtifactID,
	} {
		if !slices.Contains(answer.hits[kind], id) {
			t.Errorf("hybrid search misses keyword hit %s/%s: %v", kind, id, answer.hits)
		}
	}
	if answer.degraded != "" {
		t.Fatalf("hybrid search answered degraded %q", answer.degraded)
	}
	served.detached.Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", answer.record)
	if record.Shape != searchShapeMeaningEvery || !slices.Contains(searchStepNames(record.Steps), searchStepEmbed) {
		t.Fatalf("search ran shape %q with steps %v, want the hybrid meaning shape with embedding", record.Shape, searchStepNames(record.Steps))
	}
}

func endSearchStatementsAt(t *testing.T, served *server, at time.Duration) {
	t.Helper()
	bound := served.searchBound
	served.searchBound = at
	testcleanup.Add(t, func() { served.searchBound = bound })
}

func splitSearchStatementsAtACut(t *testing.T, served *server, meaning, keyword time.Duration) {
	t.Helper()
	budget := served.searchCutKeywordBudget
	served.searchCutKeywordBudget = keyword
	testcleanup.Add(t, func() { served.searchCutKeywordBudget = budget })
	endSearchStatementsAt(t, served, meaning+keyword)
}

// Regular and at-cut searches keep independent whole bounds and fallback budgets on each server.
// A cut-specific whole bound takes precedence, while an unset one uses that server's regular
// bound. A keyword share that would consume the whole cut bound is clamped to half.
// If this test fails because it is brittle, delete it.
func TestSearchBoundsPreservePerServerAndCutOverrides(t *testing.T) {
	t.Parallel()
	cut, err := asof.ParseCut("2026-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	present := context.Background()
	atCut := asof.WithCut(present, cut)
	for _, row := range []struct {
		name                            string
		regular, cut, keyword, fallback time.Duration
		wantRegular, wantFallback       time.Duration
		wantCutMeaning, wantCutKeyword  time.Duration
	}{
		{name: "production zero values",
			wantRegular: 15 * time.Second, wantFallback: time.Second,
			wantCutMeaning: 9 * time.Second, wantCutKeyword: 6 * time.Second},
		{name: "regular bound also supplies an unset cut bound", regular: 20 * time.Second,
			wantRegular: 20 * time.Second, wantFallback: time.Second,
			wantCutMeaning: 14 * time.Second, wantCutKeyword: 6 * time.Second},
		{name: "keyword override leaves the present alone", keyword: 2 * time.Second,
			wantRegular: 15 * time.Second, wantFallback: time.Second,
			wantCutMeaning: 13 * time.Second, wantCutKeyword: 2 * time.Second},
		{name: "present fallback override leaves the cut alone", fallback: 3 * time.Second,
			wantRegular: 15 * time.Second, wantFallback: 3 * time.Second,
			wantCutMeaning: 9 * time.Second, wantCutKeyword: 6 * time.Second},
		{name: "routed cut bound leaves the present alone", cut: 66 * time.Second,
			wantRegular: 15 * time.Second, wantFallback: time.Second,
			wantCutMeaning: 60 * time.Second, wantCutKeyword: 6 * time.Second},
		{name: "cut bound takes precedence over the regular bound", regular: 20 * time.Second, cut: 66 * time.Second,
			wantRegular: 20 * time.Second, wantFallback: time.Second,
			wantCutMeaning: 60 * time.Second, wantCutKeyword: 6 * time.Second},
		{name: "whole bounds and budgets all overridden",
			regular: 20 * time.Second, cut: 66 * time.Second, keyword: 4 * time.Second, fallback: 3 * time.Second,
			wantRegular: 20 * time.Second, wantFallback: 3 * time.Second,
			wantCutMeaning: 62 * time.Second, wantCutKeyword: 4 * time.Second},
		{name: "degraded page control", cut: 6*time.Second + 100*time.Millisecond,
			wantRegular: 15 * time.Second, wantFallback: time.Second,
			wantCutMeaning: 100 * time.Millisecond, wantCutKeyword: 6 * time.Second},
		{name: "regular bound clamps the default keyword share", regular: 4 * time.Second,
			wantRegular: 4 * time.Second, wantFallback: time.Second,
			wantCutMeaning: 2 * time.Second, wantCutKeyword: 2 * time.Second},
		{name: "cut bound clamps the default keyword share", regular: 20 * time.Second, cut: 4 * time.Second,
			wantRegular: 20 * time.Second, wantFallback: time.Second,
			wantCutMeaning: 2 * time.Second, wantCutKeyword: 2 * time.Second},
		{name: "keyword budget equal to the cut bound is clamped",
			regular: 20 * time.Second, cut: 8 * time.Second, keyword: 8 * time.Second,
			wantRegular: 20 * time.Second, wantFallback: time.Second,
			wantCutMeaning: 4 * time.Second, wantCutKeyword: 4 * time.Second},
		{name: "keyword budget greater than the cut bound is clamped",
			regular: 20 * time.Second, cut: 8 * time.Second, keyword: 9 * time.Second,
			wantRegular: 20 * time.Second, wantFallback: time.Second,
			wantCutMeaning: 4 * time.Second, wantCutKeyword: 4 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			served := &server{serverSearchState: serverSearchState{
				searchBound: row.regular, cutStatementBound: row.cut,
				searchCutKeywordBudget: row.keyword, searchFallbackBudget: row.fallback,
			}}
			if got := served.statementBound(); got != row.wantRegular {
				t.Errorf("regular statement bound = %s, want %s", got, row.wantRegular)
			}
			if meaning, fallback := served.searchBounds(present); meaning != row.wantRegular || fallback != row.wantFallback {
				t.Errorf("present bounds = (%s, %s), want (%s, %s)",
					meaning, fallback, row.wantRegular, row.wantFallback)
			}
			if meaning, keyword := served.searchBounds(atCut); meaning != row.wantCutMeaning || keyword != row.wantCutKeyword {
				t.Errorf("cut bounds = (%s, %s), want (%s, %s)",
					meaning, keyword, row.wantCutMeaning, row.wantCutKeyword)
			}
			other := &server{}
			if meaning, fallback := other.searchBounds(present); meaning != 15*time.Second || fallback != time.Second {
				t.Errorf("another server's present bounds = (%s, %s), want (15s, 1s)", meaning, fallback)
			}
			if meaning, keyword := other.searchBounds(atCut); meaning != 9*time.Second || keyword != 6*time.Second {
				t.Errorf("another server's cut bounds = (%s, %s), want (9s, 6s)", meaning, keyword)
			}
		})
	}
}

func holdMeaningStatements(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	return holdLock(t, database, "lock table embeddings in access exclusive mode")
}

func holdKeywordStatements(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	return holdLock(t, database, "lock table message_blocks in access exclusive mode")
}

// A meaning search of the present needs the BM25 plan settings before its first read, which
// beginMeaningRead gives it; a meaning search at a cut and a related-item check
// (beginMeaningScan) must keep the connection's setting.
// If this test fails because it is brittle, delete it.
func TestMeaningScanUsesBM25SettingsOnlyForPresentSearch(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["enable_seqscan"] = "on"
	})
	deps.Store = database
	ctx := context.Background()
	served := directServer(deps)
	cut := databaseCut(t, database)
	atCut := searchParameters{text: "orrery", project: "ORRERY", limit: searchDefaultLimit, viewer: everyProjectViewer,
		versions: &store.TextVersions{Cut: cut.Time()}}
	for _, tc := range []struct {
		name  string
		begin func() (pgx.Tx, error)
		want  string
	}{
		{"related-item check", func() (pgx.Tx, error) { return served.beginMeaningScan(ctx) }, "on"},
		{"meaning search at a cut", func() (pgx.Tx, error) {
			return served.beginMeaningRead(asof.WithCut(ctx, cut), atCut, searchStatementBound)
		}, "on"},
		{"meaning search of the present", func() (pgx.Tx, error) {
			return served.beginMeaningRead(ctx, searchParameters{text: "orrery", limit: searchDefaultLimit, viewer: everyProjectViewer}, searchStatementBound)
		}, "off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := tc.begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var got string
			if err := tx.QueryRow(ctx, "show enable_seqscan").Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("enable_seqscan = %q, want %q", got, tc.want)
			}
		})
	}
}

// A meaning query's transaction carries the server's own bound, read from the transaction itself
// rather than from the list that set it: a search whose caller has gone cannot be cancelled while
// the pool is full, since pgx cancels out of band and a CancelRequest needs a connection of its
// own, so the statement has to end itself. The connection check is read beside it, the other half
// of that: a backend whose client closed its connection ends its statement within a second. It
// holds for the transaction a meaning search opens
// (beginMeaningRead, under the bound searchBounds gives it, as runMeaningSearch does) and for a
// related-item check's (beginMeaningScan).
//
// The settings are local to the transaction, so the connection goes back to the pool without them.
func TestMeaningScanAppliesTheServersBoundToItsTransaction(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	served := directServer(deps)
	for _, scan := range []struct {
		name  string
		begin func() (pgx.Tx, error)
	}{
		{"meaning search", func() (pgx.Tx, error) {
			bound, _ := served.searchBounds(ctx)
			return served.beginMeaningRead(ctx, searchParameters{text: "orrery", project: "ORRERY", limit: searchDefaultLimit, viewer: everyProjectViewer}, bound)
		}},
		{"related-item check", func() (pgx.Tx, error) { return served.beginMeaningScan(ctx) }},
	} {
		t.Run(scan.name, func(t *testing.T) {
			tx, err := scan.begin()
			if err != nil {
				t.Fatalf("begin the meaning scan: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()

			var timeout, check string
			if err := tx.QueryRow(ctx, `select current_setting('statement_timeout'), current_setting('client_connection_check_interval')`).Scan(&timeout, &check); err != nil {
				t.Fatalf("read the settings the meaning transaction applies: %v", err)
			}
			if timeout != "15s" {
				t.Fatalf("statement_timeout = %q in a meaning query's transaction, want 15s: the server's own bound is what "+
					"ends a search whose caller has gone, since pgx cannot deliver a cancellation when the pool is full", timeout)
			}
			if check != "1s" {
				t.Fatalf("client_connection_check_interval = %q in a meaning query's transaction, want 1s: the check is what "+
					"ends a statement whose client closed its connection before the bound does", check)
			}

			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("roll the meaning transaction back: %v", err)
			}
			var pooled, pooledCheck string
			if err := database.Pool.QueryRow(ctx, `select current_setting('statement_timeout'),
				current_setting('client_connection_check_interval')`).Scan(&pooled, &pooledCheck); err != nil {
				t.Fatalf("read statement_timeout and client_connection_check_interval outside a meaning transaction: %v", err)
			}
			if pooled == "15s" || pooledCheck == "1s" {
				t.Fatalf("statement_timeout = %q and client_connection_check_interval = %q outside the meaning transaction, "+
					"want the server's own defaults: `set local` must not follow a pooled connection to the next request", pooled, pooledCheck)
			}
		})
	}
}

// The keyword statement's transaction carries the same bound and the same connection check as a
// meaning query's, read with `show` inside the transaction a keyword search opens (beginKeywordRead), and the
// server's own defaults outside it before and after: both are local to the transaction, so the
// connection goes back to the pool without them.
// If this test fails because it is brittle, delete it.
func TestKeywordScanAppliesTheBoundAndTheConnectionCheckToItsTransaction(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	defaultTimeout, defaultCheck := showSearchScanSettings(t, database.Pool, "before the keyword scan")
	if defaultTimeout == "15s" || defaultCheck == "1s" {
		t.Fatalf("statement_timeout = %q and client_connection_check_interval = %q on the pool before any scan, "+
			"want defaults other than the scan's, or this test reads nothing", defaultTimeout, defaultCheck)
	}

	tx, err := directServer(deps).beginKeywordRead(ctx, searchParameters{text: "orrery", limit: searchDefaultLimit, viewer: everyProjectViewer}, searchStatementBound)
	if err != nil {
		t.Fatalf("begin the keyword scan: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if timeout, check := showSearchScanSettings(t, tx, "inside the keyword scan"); timeout != "15s" || check != "1s" {
		t.Fatalf("statement_timeout = %q and client_connection_check_interval = %q in the keyword statement's "+
			"transaction, want 15s and 1s", timeout, check)
	}

	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the keyword transaction back: %v", err)
	}
	if timeout, check := showSearchScanSettings(t, database.Pool, "after the keyword scan"); timeout != defaultTimeout || check != defaultCheck {
		t.Fatalf("statement_timeout = %q and client_connection_check_interval = %q outside the keyword transaction, "+
			"want the defaults %q and %q: `set local` must not follow a pooled connection to the next request",
			timeout, check, defaultTimeout, defaultCheck)
	}
}

func showSearchScanSettings(t *testing.T, q queryer, where string) (timeout, check string) {
	t.Helper()
	ctx := context.Background()
	if err := q.QueryRow(ctx, `show statement_timeout`).Scan(&timeout); err != nil {
		t.Fatalf("show statement_timeout %s: %v", where, err)
	}
	if err := q.QueryRow(ctx, `show client_connection_check_interval`).Scan(&check); err != nil {
		t.Fatalf("show client_connection_check_interval %s: %v", where, err)
	}
	return timeout, check
}

// A setting the server refuses fails the whole scan's setup, and beginMeaningScan rolls the
// transaction it opened back rather than handing the caller a half-set one or leaving the
// connection it was opened on acquired for good. The settings are one Exec now, so a refused
// entry fails the statement the sound ones were sent in, and the rollback is the only thing
// that returns the connection: the pool's count of acquired connections is what reads it.
//
// The refused entry is a bad duration for statement_timeout, a parameter Postgres itself
// defines: hnsw.ef_search is pgvector's, and a server that has not loaded the module reads it
// as a placeholder and takes any text for it.
//
//nolint:paralleltest // it writes the package variable searchMeaningScan.
func TestMeaningScanRollsBackWhenASettingFails(t *testing.T) {
	_, database, deps := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	healthy := searchMeaningScan
	searchMeaningScan = []string{`set local statement_timeout = 'not a duration'`}
	testcleanup.Add(t, func() { searchMeaningScan = healthy })

	before := database.Pool.Stat().AcquiredConns()
	tx, err := directServer(deps).beginMeaningScan(ctx)
	if err == nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("begin the meaning scan over a setting the server refuses = no error, want the failure reported")
	}
	if tx != nil {
		t.Fatalf("begin the meaning scan answered a transaction beside its error (%v), want none", err)
	}
	if got := database.Pool.Stat().AcquiredConns(); got != before {
		t.Fatalf("the pool holds %d acquired connections after a failed meaning scan, want %d: the transaction a "+
			"setting failed on is rolled back here, never left holding its connection", got, before)
	}
}

// A meaning statement timeout returns 503 SEARCH_TIMEOUT and names the bound when the
// keyword fallback finds no matches.
//
// It holds for a search naming no kind, which runs searchQueryMeaning, and for one naming the
// issue's kind, which runs the meaning statement of its own set of kinds (searchKinds.statements)
// in a transaction beginMeaningScan opens the same way.
//
// The bounded search runs while embeddings is held (holdMeaningStatements), so its meaning
// statement cannot answer before the shortened bound ends it. A server that held no bound on the
// statement would wait for that lock until the shared wait (searchBeforeTheBinaryDeadline) fails
// the case by name, before the test binary's deadline.
func TestSearchReportsAMeaningStatementTheServerEnded(t *testing.T) {
	t.Parallel()
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		"wibbleflorp":                   queryVector(),
	}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "BOUND", title, spec)
	processAllPending(t, database, embedder)

	for _, search := range []struct{ name, query string }{
		{"no kind", "q=wibbleflorp"},
		{"kind issue", "q=wibbleflorp&kind=issue"},
	} {
		t.Run(search.name, func(t *testing.T) {
			healthy := searchResponse(t, handler, search.query)
			if healthy.Degraded != "" || len(healthy.Results) != 1 || healthy.Results[0].ID != issue.Key {
				t.Fatalf("search before the bound was shortened = %+v, want the issue %s found by meaning", healthy, issue.Key)
			}

			const bound = time.Millisecond
			endSearchStatementsAt(t, served, bound)
			release := holdMeaningStatements(t, database)
			ended := searchBeforeTheBinaryDeadline(t, handler, aliceSearch(context.Background(), "/api/v1/search", search.query))
			release()
			requireSearchTimedOut(t, ended, bound, issue.Key)
		})
	}
}

// A meaning statement timeout returns marked keyword hits when the keyword read succeeds. The test
// races the meaning statement's bound alone: the keyword fallback's takes a value past any run
// (searchFallbackBudget), so beside the package's other tests a slow keyword read is not a timeout.
func TestSearchReturnsMarkedKeywordHitsAfterMeaningTimeout(t *testing.T) {
	t.Parallel()
	const title, query = "Celestial navigation device maintenance", "navigation"
	embedder := &fakeEmbedder{vectors: map[string][]float32{query: queryVector()}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "BOUND", title, "Routine upkeep notes.")
	endSearchStatementsAt(t, served, 100*time.Millisecond)
	served.searchFallbackBudget = pastTheRun
	release := holdMeaningStatements(t, database)
	answer := searchBeforeTheBinaryDeadline(t, handler, aliceSearch(t.Context(), "/api/v1/search", "q="+query))
	release()

	if answer.Code != http.StatusOK {
		t.Fatalf("search with keyword matches after meaning timeout: status=%d body=%s, want 200", answer.Code, answer.Body)
	}
	var result displaymodel.SearchResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Degraded != "meaning_timeout" || len(result.Results) != 1 || result.Results[0].ID != issue.Key {
		t.Fatalf("search after meaning timeout: degraded=%q results=%+v, want meaning_timeout and %s",
			result.Degraded, result.Results, issue.Key)
	}
}

// The bounded search runs while message_blocks is held (holdKeywordStatements), so its keyword
// statement cannot answer before the shortened bound ends it. A server that held no bound on the
// statement would wait for that lock until the shared wait (searchBeforeTheBinaryDeadline) fails
// the case by name, before the test binary's deadline.
func TestSearchReportsAKeywordStatementTheServerEnded(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "KBOUND", "Quillmotor gearbox maintenance", "Routine upkeep notes.")
	for _, path := range []struct {
		name, path, query string
		degraded          bool
	}{
		{"keywords only", "/api/v1/search/results", "q=quillmotor&keywords_only=true", false},
		{"keywords only, kind issue", "/api/v1/search/results", "q=quillmotor&keywords_only=true&kind=issue", false},
		{"degraded because no embedder is configured", "/api/v1/search", "q=quillmotor", true},
		{"degraded because no embedder is configured, kind issue", "/api/v1/search", "q=quillmotor&kind=issue", true},
		{"exact issue key", "/api/v1/search/results", "q=" + issue.Key + "&kind=issue", false},
	} {
		t.Run(path.name, func(t *testing.T) {
			healthy := searchResponseOn(t, handler, path.path, path.query)
			if (healthy.Degraded != "") != path.degraded || len(healthy.Results) != 1 || healthy.Results[0].ID != issue.Key {
				t.Fatalf("search before the bound was shortened = %+v, want the issue %s found by keywords, degraded %v",
					healthy, issue.Key, path.degraded)
			}

			const bound = time.Millisecond
			endSearchStatementsAt(t, served, bound)
			release := holdKeywordStatements(t, database)
			ended := searchBeforeTheBinaryDeadline(t, handler, aliceSearch(context.Background(), path.path, path.query))
			release()
			requireSearchTimedOut(t, ended, bound, issue.Key)
		})
	}
}

// A search whose client has left is not a timeout of the server's, whatever Postgres answered its
// statement with: the route answers it as a request its client closed, never 503
// SEARCH_TIMEOUT. Postgres ends a statement with SQLSTATE 57014 for its bound and for the
// CancelRequest a client sends as it leaves alike, so the route tells the two apart by whether
// the request's context had ended when the 57014 came back (searchFailed).
//
// A client that leaves while pgx still reads ends that read with the context's own error, which
// no reading of 57014 takes for the bound; the case that needs the context read is the 57014
// that meets a context already ended. The test stages that meeting with no race: the search runs
// while embeddings is held (holdMeaningStatements) under a shortened bound, which ends its
// meaning statement with 57014, and the tracer ends the request's context the moment that answer
// comes back (leaveAsTheStatementEnds), before the search reads it. A route that read every
// 57014 as its bound answers this search 503 SEARCH_TIMEOUT.
func TestASearchWhoseClientLeftIsNotATimeout(t *testing.T) {
	t.Parallel()
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		"wibbleflorp":                   queryVector(),
	}}
	leaving := &leaveAsTheStatementEnds{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, tracer: leaving})
	issue := createInteractionIssue(t, handler, "LEFT", title, spec)
	processAllPending(t, database, embedder)
	healthy := searchResponse(t, handler, "q=wibbleflorp")
	if healthy.Degraded != "" || len(healthy.Results) != 1 || healthy.Results[0].ID != issue.Key {
		t.Fatalf("search before the bound was shortened = %+v, want the issue %s found by meaning", healthy, issue.Key)
	}

	endSearchStatementsAt(t, served, time.Millisecond)
	release := holdMeaningStatements(t, database)
	ctx, leave := context.WithCancel(context.Background())
	testcleanup.Add(t, leave)
	answer := searchBeforeTheBinaryDeadline(t, handler,
		aliceSearch(context.WithValue(ctx, leaveKey{}, leave), "/api/v1/search", "q=wibbleflorp"))
	release()
	if !leaving.left.Load() {
		t.Fatalf("no statement of the search came back ended by the server, so its client never left: the search "+
			"answered %d %s", answer.Code, answer.Body.String())
	}
	if answer.Code == http.StatusServiceUnavailable || strings.Contains(answer.Body.String(), "SEARCH_TIMEOUT") {
		t.Fatalf("a search whose client had left when Postgres's %s came back answered %d %s, want no 503 "+
			"SEARCH_TIMEOUT: nobody waited on the bound", pgerrcode.QueryCanceled, answer.Code, answer.Body.String())
	}
}

func TestASearchWhoseCallerEndsDuringItsKeywordFallbackIsNotATimeout(t *testing.T) {
	t.Parallel()
	for _, server := range []struct {
		name       string
		hedgeAfter time.Duration
	}{
		{name: "on a server with no hedge"},
		{name: "on a server that hedges", hedgeAfter: 100 * time.Millisecond},
	} {
		t.Run(server.name, func(t *testing.T) {
			requireTheFallbacksCallerReported(t, server.hedgeAfter)
		})
	}
}

func requireTheFallbacksCallerReported(t *testing.T, hedgeAfter time.Duration) {
	t.Helper()
	const bound, fallback = time.Hour, 2 * time.Hour
	fake := clocktest.New(time.Now())
	w := newHedgeWorldOn(t, hedgeAfter, fake)
	endSearchStatementsAt(t, w.served, bound)
	w.served.searchFallbackBudget = fallback
	sources, keyword := searchExactNumberSourcesSQL(), searchKinds(0).statements().exactNumber.keyword

	leaves := func(t *testing.T) (context.Context, func()) {
		ctx, leave := context.WithCancel(t.Context())
		testcleanup.Add(t, leave)
		return ctx, leave
	}
	runsOut := func(t *testing.T) (context.Context, func()) {
		callers := clocktest.New(time.Now())
		ctx, cancel := callers.WithDeadline(t.Context(), callers.Now().Add(time.Minute))
		testcleanup.Add(t, cancel)
		return ctx, func() { callers.Advance(time.Minute) }
	}
	stays := func(t *testing.T) (context.Context, func()) {
		return t.Context(), func() { fake.Advance(fallback) }
	}
	endDuringTheFallback := func(t *testing.T, search, end func()) {
		t.Helper()
		sourcesHeld := w.trace.holdStart(t, sources)
		meaningEnded := w.trace.holdRollbackAfter(t, sources)
		keywordHeld := w.trace.holdStart(t, keyword)
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			search()
		}()
		testwait.Receive(t, "the meaning read to reach its exact number's sources", sourcesHeld.reached())
		fake.Advance(bound)
		sourcesHeld.release()
		testwait.Receive(t, "the meaning read to end at its bound", meaningEnded.reached())
		meaningEnded.release()
		testwait.Receive(t, "the keyword fallback to reach its statement", keywordHeld.reached())
		end()
		keywordHeld.release()
		testwait.Receive(t, "the search to return", returned)
		w.served.detached.Wait()
	}
	requireRecord := func(t *testing.T, words, status string, httpStatus int) {
		t.Helper()
		record := oneSearchRecord(t, w.database, "words = $1", words)
		written := 0
		if record.HTTPStatus != nil {
			written = *record.HTTPStatus
		}
		if record.Status != status || written != httpStatus {
			t.Errorf("the search of %s records %s and the HTTP status %d, want %s and %d", words, record.Status, written, status, httpStatus)
		}
		var last []searchStep
		for _, step := range record.Steps[max(0, len(record.Steps)-2):] {
			last = append(last, searchStep{Name: step.Name, Outcome: step.Outcome})
		}
		want := []searchStep{
			{Name: searchStepStatement, Outcome: searchOutcomeTimedOut},
			{Name: searchStepKeywordFallback, Outcome: status},
		}
		if !slices.EqualFunc(last, want, func(a, b searchStep) bool { return a.Name == b.Name && a.Outcome == b.Outcome }) {
			t.Errorf("the search of %s ends with the steps %+v, want %+v", words, last, want)
		}
	}

	for _, row := range []struct {
		name, words string
		caller      func(t *testing.T) (ctx context.Context, end func())
		status      string
		httpStatus  int
	}{
		{"a request whose client leaves", "47011001601", leaves, searchOutcomeCanceled, accesslog.StatusClientClosed},
		{"a request whose client stays", "47011001602", stays, searchOutcomeTimedOut, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, end := row.caller(t)
			answer := httptest.NewRecorder()
			endDuringTheFallback(t, func() {
				w.handler.ServeHTTP(answer, aliceSearch(ctx, "/api/v1/search", "q="+row.words))
			}, end)
			requireRecord(t, row.words, row.status, row.httpStatus)
			if row.status == searchOutcomeTimedOut {
				requireSearchTimedOut(t, answer, bound, w.issue)
			} else if answer.Code == http.StatusServiceUnavailable || strings.Contains(answer.Body.String(), "SEARCH_TIMEOUT") {
				t.Errorf("the search whose client left during its keyword fallback answered %d %s, want no 503 SEARCH_TIMEOUT",
					answer.Code, answer.Body.String())
			}
		})
	}

	asking := httptest.NewRequest(http.MethodPost, "/api/v2/going-requests", nil)
	search := w.served.goingSearch(searchorigin.ForAnswerRun(asking), "", model.Actor{}, model.BrowserActor("alice"))
	for _, row := range []struct {
		name, words string
		caller      func(t *testing.T) (ctx context.Context, end func())
		status      string
		want        error
		bound       time.Duration
	}{
		{"an answer run that is cancelled", "47011001603", leaves, searchOutcomeCanceled, context.Canceled, 0},
		{"an answer run whose deadline passes", "47011001604", runsOut, searchOutcomeCanceled, context.DeadlineExceeded, 0},
		{"an answer run that goes on", "47011001605", stays, searchOutcomeTimedOut, errSearchTimedOut, bound},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, end := row.caller(t)
			var err error
			endDuringTheFallback(t, func() { _, err = search(ctx, row.words) }, end)
			requireRecord(t, row.words, row.status, 0)
			var ended *endedSearchStatement
			var named time.Duration
			if errors.As(err, &ended) {
				named = ended.bound
			}
			if timedOut := errors.Is(err, errSearchTimedOut); !errors.Is(err, row.want) || timedOut != (row.bound > 0) || timedOut && named != row.bound {
				t.Errorf("the search returned %v (a search timeout: %t, naming the bound %s), want %v naming the bound %s",
					err, timedOut, named, row.want, row.bound)
			}
		})
	}
}

func TestASearchWhoseCallerEndsBeforeItsKeywordFallbackCanStartIsNotATimeout(t *testing.T) {
	t.Parallel()
	for _, hedgeAfter := range []time.Duration{0, 100 * time.Millisecond} {
		t.Run(hedgeAfter.String(), func(t *testing.T) {
			const bound = time.Hour
			fake := clocktest.New(time.Now())
			w := newHedgeWorldOn(t, hedgeAfter, fake)
			endSearchStatementsAt(t, w.served, bound)
			w.served.searchFallbackBudget = time.Nanosecond
			asking := httptest.NewRequest(http.MethodPost, "/api/v2/going-requests", nil)
			search := w.served.goingSearch(searchorigin.ForAnswerRun(asking), "", model.Actor{}, model.BrowserActor("alice"))
			for _, row := range []struct {
				name, words string
				want        error
			}{
				{"the caller cancels", "47011001701", context.Canceled},
				{"the caller's deadline ends", "47011001702", context.DeadlineExceeded},
				{"the caller stays", "47011001703", errSearchTimedOut},
			} {
				t.Run(row.name, func(t *testing.T) {
					callers := clocktest.New(time.Now())
					ctx, cancel := callers.WithDeadline(t.Context(), callers.Now().Add(time.Minute))
					testcleanup.Add(t, cancel)
					sources := searchExactNumberSourcesSQL()
					sourcesHeld := w.trace.holdStart(t, sources)
					meaningEnded := w.trace.holdRollbackAfter(t, sources)
					returned := make(chan error, 1)
					go func() {
						_, err := search(ctx, row.words)
						returned <- err
					}()
					testwait.Receive(t, "the meaning read to reach its exact number's sources", sourcesHeld.reached())
					fake.Advance(bound)
					sourcesHeld.release()
					testwait.Receive(t, "the meaning read to end at its bound", meaningEnded.reached())
					switch row.want {
					case context.Canceled:
						cancel()
					case context.DeadlineExceeded:
						callers.Advance(time.Minute)
					}
					meaningEnded.release()
					err := testwait.Receive(t, "the search with no fallback budget to return", returned)
					w.served.detached.Wait()
					var ended *endedSearchStatement
					wantBound := time.Duration(0)
					status := searchOutcomeCanceled
					if row.want == errSearchTimedOut {
						wantBound, status = bound, searchOutcomeTimedOut
					}
					named := time.Duration(0)
					if errors.As(err, &ended) {
						named = ended.bound
					}
					if timedOut := errors.Is(err, errSearchTimedOut); !errors.Is(err, row.want) || timedOut != (wantBound > 0) || timedOut && named != wantBound {
						t.Errorf("the search without a fallback returned %v with bound %s, want %v with bound %s", err, named, row.want, wantBound)
					}
					record := oneSearchRecord(t, w.database, "words = $1", row.words)
					if record.Status != status {
						t.Errorf("the search without a fallback records %s, want %s", record.Status, status)
					}
					for _, step := range record.Steps {
						if step.Name == searchStepKeywordFallback {
							t.Errorf("the search with no fallback budget ran a fallback: %+v", record.Steps)
						}
					}
				})
			}
		})
	}
}

func TestASearchOutOfTimeWhoseClientLeavesDuringItsRollbackIsNotATimeout(t *testing.T) {
	t.Parallel()
	const bound = time.Hour
	fake := clocktest.New(time.Now())
	w := newHedgeWorldOn(t, 0, fake)
	endSearchStatementsAt(t, w.served, bound)
	keywordsAlone := func(number string) url.Values { return url.Values{"q": {number}, "keywords_only": {"true"}} }
	for _, row := range []struct {
		name, lastRead string
		query          url.Values
		leaves         bool
		status         string
		httpStatus     int
	}{
		{"an exact issue key whose client leaves", searchKeyProjectReadableSQL, issuesAlone(w.issue), true,
			searchOutcomeCanceled, accesslog.StatusClientClosed},
		{"an exact issue key whose client stays", searchKeyProjectReadableSQL, issuesAlone(strings.ToLower(w.issue)), false,
			searchOutcomeTimedOut, http.StatusServiceUnavailable},
		{"a number by keywords alone whose client leaves", searchExactNumberSourcesSQL(), keywordsAlone("47011001801"), true,
			searchOutcomeCanceled, accesslog.StatusClientClosed},
		{"a number by keywords alone whose client stays", searchExactNumberSourcesSQL(), keywordsAlone("47011001802"), false,
			searchOutcomeTimedOut, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, leave := context.WithCancel(t.Context())
			testcleanup.Add(t, leave)
			lastRead := w.trace.holdStart(t, row.lastRead)
			rollback := w.trace.holdRollbackAfter(t, row.lastRead)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answer := httptest.NewRecorder()
				w.handler.ServeHTTP(answer, aliceSearch(ctx, "/api/v1/search/results", row.query.Encode()))
				answered <- answer
			}()
			testwait.Receive(t, "the search to reach the read its time runs out in", lastRead.reached())
			fake.Advance(bound)
			lastRead.release()
			testwait.Receive(t, "the search out of time to roll back", rollback.reached())
			if row.leaves {
				leave()
			}
			rollback.release()
			answer := testwait.Receive(t, "the search out of time to answer", answered)
			w.served.detached.Wait()
			if !row.leaves {
				requireSearchTimedOut(t, answer, bound, w.issue)
			} else if answer.Code == http.StatusServiceUnavailable || strings.Contains(answer.Body.String(), "SEARCH_TIMEOUT") {
				t.Errorf("the search whose client left during its rollback answered %d %s, want no 503 SEARCH_TIMEOUT", answer.Code, answer.Body)
			}
			record := oneSearchRecord(t, w.database, "words = $1", row.query.Get("q"))
			written := 0
			if record.HTTPStatus != nil {
				written = *record.HTTPStatus
			}
			if record.Status != row.status || written != row.httpStatus {
				t.Errorf("the search records %s and the HTTP status %d, want %s and %d", record.Status, written, row.status, row.httpStatus)
			}
		})
	}
}

type leaveKey struct{}

type leaveAsTheStatementEnds struct {
	left atomic.Bool
}

func (l *leaveAsTheStatementEnds) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (l *leaveAsTheStatementEnds) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if leave, ok := ctx.Value(leaveKey{}).(context.CancelFunc); ok && searchStatementEnded(data.Err) {
		l.left.Store(true)
		leave()
	}
}

func aliceSearch(ctx context.Context, path, query string) *http.Request {
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, path+"?"+query, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	return request
}

func searchBeforeTheBinaryDeadline(t *testing.T, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	testwait.Returns(t, "the search to answer", func() { handler.ServeHTTP(recorder, request) })
	return recorder
}

func requireSearchTimedOut(t *testing.T, answer *httptest.ResponseRecorder, bound time.Duration, found string) {
	t.Helper()
	if answer.Code != http.StatusServiceUnavailable {
		t.Fatalf("search under a statement the server ends: status=%d body=%s, want 503 SEARCH_TIMEOUT",
			answer.Code, answer.Body.String())
	}
	refusal := decodeBody[apiErrorBody](t, answer)
	if want := "the search did not finish within its " + bound.String() + " bound, so its result is unknown: this is not an empty result"; refusal.Code != "SEARCH_TIMEOUT" || !strings.Contains(refusal.Error, want) {
		t.Fatalf("search under a statement the server ends answered %s, want the code SEARCH_TIMEOUT and an error "+
			"naming the %s bound in force and saying its result is unknown (%q)", answer.Body.String(), bound, want)
	}
	if strings.Contains(strings.ToLower(refusal.Error), "try again") {
		t.Fatalf("search under a statement the server ends answered %q, want no advice to try again: a refusal every caller repeats multiplies the load that caused it", refusal.Error)
	}
	if strings.Contains(answer.Body.String(), found) {
		t.Fatalf("search under a statement the server ends answered results: %s", answer.Body.String())
	}
}

// The related-item check reports a meaning statement the server ended the way it already reports
// a meaning search that did not answer: the check is still made, by keywords alone, and
// says why. Before this it would have read the server's own bound as "meaning search failed",
// which is what it says when something broke.
//
// The check answers when the statement is ended rather than at the end of its meaning allowance,
// which is what tells the two apart: the statement was ended, not waited out. Here that allowance
// and the check's own are pastTheRun (server.meaningBound, server.suggestionTimeout), longer than
// any run of the test binary, so neither can end a check here: the meaning allowance is a real
// deadline (runRelatedCheck's context.WithDeadline), on no clock a test sets. Both are set before
// the first check, so the healthy check and the ended one run on one server under the same
// allowances, and no field is written while a stage of the first check still runs. The second
// check runs while embeddings is held (holdMeaningStatements), so its meaning statement cannot
// answer before the shortened bound ends it: a check that answered at all answered because the
// server ended the statement, and one that waited the allowance out fails by name at the shared
// wait's end (testwait.Returns), before the binary's deadline. The text shares one word with the
// issue and means the same thing, so the keyword stage has the item to fall back on and the
// meaning stage has a reason to be running at all.
func TestRelatedCheckReportsAMeaningStatementTheServerEndedAsATimeout(t *testing.T) {
	t.Parallel()
	const title, spec = "Nightly backups overrun their window", "The backup job runs past six in the morning."
	const text = "Nightly snapshots finish late"
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		text:                            queryVector(),
	}}
	handler, database, srv := meaningServer(t, embedder)
	createSuggestionProject(t, handler, "MBOUND")
	key := createSearchIssue(t, handler, "MBOUND", title, spec)
	processAllPending(t, database, embedder)
	srv.meaningBound, srv.suggestionTimeout = pastTheRun, pastTheRun

	checked := withHeldViewer(context.Background(), everyProjectViewer)
	var healthy *displaymodel.Suggestions
	testwait.Returns(t, "the check before the bound was shortened", func() {
		healthy = srv.relatedCheck(checked, relatedInput{project: "MBOUND", text: text, viewer: fixedRelatedViewer(everyProjectViewer)})
	})
	if healthy.Search != "meaning_and_keywords" || healthy.SearchNote != "" {
		t.Fatalf("suggestions = %+v before the bound was shortened, want found by meaning and keywords", healthy)
	}

	endSearchStatementsAt(t, srv, time.Millisecond)
	release := holdMeaningStatements(t, database)
	var suggestions *displaymodel.Suggestions
	testwait.Returns(t, "the check whose meaning statement the server ends", func() {
		suggestions = srv.relatedCheck(checked, relatedInput{project: "MBOUND", text: text, viewer: fixedRelatedViewer(everyProjectViewer)})
	})
	release()
	if suggestions.Outcome != "found" || suggestions.Search != "keywords_only" ||
		suggestions.SearchNote != "meaning search did not answer within "+pastTheRun.String() {
		t.Fatalf("suggestions = %+v, want found by keywords only, the server having ended the meaning statement", suggestions)
	}
	if !slices.Contains(relatedOwnerKeys(suggestions.Related), key) {
		t.Fatalf("related = %+v, want %s from the keyword search", suggestions.Related, key)
	}
}

func searchTransactionBegins(sql string) bool {
	text := strings.ToLower(strings.TrimSpace(sql))
	return text == "begin" || strings.HasPrefix(text, "begin ") || strings.HasPrefix(text, "start transaction")
}

func searchTransactionEnds(sql string) bool {
	switch strings.ToLower(strings.TrimSpace(sql)) {
	case "commit", "rollback", "end", "abort":
		return true
	}
	return false
}

type backendStatement struct {
	pid uint32
	sql string
}

type backendStatements struct {
	mu   sync.Mutex
	seen []backendStatement
}

func (b *backendStatements) record(conn *pgx.Conn, sql string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seen = append(b.seen, backendStatement{pid: conn.PgConn().PID(), sql: sql})
}

func (b *backendStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	b.record(conn, data.SQL)
	return ctx
}

func (b *backendStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (b *backendStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (b *backendStatements) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	b.record(conn, data.SQL)
}

func (b *backendStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (b *backendStatements) statements() []backendStatement {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.seen)
}

var searchBoundSetting = store.StatementTimeoutSetting(15 * time.Second)

func unboundedBecause(seen []backendStatement, at int, apart, timeLeft bool, setting string, more ...string) string {
	settings := append([]string{setting}, more...)
	pid := seen[at].pid
	missing := slices.Clone(settings)
	var ran []string
	for earlier := at - 1; earlier >= 0; earlier-- {
		if seen[earlier].pid != pid {
			continue
		}
		text := strings.ToLower(strings.TrimSpace(seen[earlier].sql))
		switch {
		case searchTransactionEnds(text):
			return fmt.Sprintf("it ran on backend %d in no transaction: the last one there ended (%s) before it and none began after",
				pid, text)
		case searchTransactionBegins(text):
			if len(missing) == 0 {
				return ""
			}
			transactionRan := "the transaction ran no `set local` statement"
			if len(ran) > 0 {
				slices.Reverse(ran)
				transactionRan = fmt.Sprintf("the transaction ran %q", ran)
			}
			return fmt.Sprintf("it ran on backend %d in a transaction that did not run %q after its begin (apart: %t); %s",
				pid, settings, apart, transactionRan)
		case strings.HasPrefix(text, "set local "):
			ran = append(ran, strings.TrimSpace(seen[earlier].sql))
			held := strings.Split(text, "; ")
			holds := func(wanted string) bool {
				return slices.ContainsFunc(held, func(setting string) bool {
					return setting == wanted || timeLeft && statementTimeoutWithin(setting, wanted)
				})
			}
			if apart {
				missing = slices.DeleteFunc(missing, holds)
			} else if !slices.ContainsFunc(settings, func(wanted string) bool { return !holds(wanted) }) {
				missing = nil
			}
		}
	}
	return fmt.Sprintf("it ran on backend %d, which began no transaction before it", pid)
}

func statementTimeoutWithin(setting, wanted string) bool {
	const prefix = "set local statement_timeout = "
	left, isTimeout := strings.CutPrefix(setting, prefix)
	most, wantsTimeout := strings.CutPrefix(wanted, prefix)
	if !isTimeout || !wantsTimeout {
		return false
	}
	leftMS, leftErr := strconv.ParseInt(left, 10, 64)
	mostMS, mostErr := strconv.ParseInt(most, 10, 64)
	return leftErr == nil && mostErr == nil && leftMS >= 1 && leftMS <= mostMS
}

type refusingQueryEmbedder struct {
	*fakeEmbedder
	refused string
}

func (e refusingQueryEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	if inputType == embed.InputQuery && slices.Contains(texts, e.refused) {
		return nil, errors.New("the model service did not answer")
	}
	return e.fakeEmbedder.Embed(ctx, texts, inputType)
}

const (
	searchKeywordField       = "keyword"
	searchMeaningEveryField  = "meaningEvery"
	searchMeaningScopedField = "meaningScoped"
	searchMeaningJoinedField = "meaningJoined"
)

type searchStatementField struct{ name, text string }

func (s *searchStatements) fields() [4]searchStatementField {
	return [...]searchStatementField{
		{searchKeywordField, s.keyword},
		{searchMeaningEveryField, s.meaningEvery},
		{searchMeaningScopedField, s.meaningScoped},
		{searchMeaningJoinedField, s.meaningJoined},
	}
}

func searchSetStatementName(set searchKinds, field string) string {
	return fmt.Sprintf("set %d %s", set, field)
}

func searchKindsAsked(set searchKinds) []string {
	var asked []string
	for index, kind := range searchIndexedKinds {
		if set&(1<<index) == 0 {
			asked = append(asked, kind)
		}
	}
	return asked
}

const searchReadName = "the bm25 read"

func TestEverySearchStatementRunsInsideItsBoundedTransaction(t *testing.T) {
	t.Parallel()
	const degradedQuery, anyWordQuery = "lighthouse keeper", "lighthouse zzzabsent"
	embedder := refusingQueryEmbedder{fakeEmbedder: &fakeEmbedder{vectors: map[string][]float32{anyWordQuery: queryVector()}}, refused: degradedQuery}
	statements := &backendStatements{}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, tracer: statements})
	issue := createInteractionIssue(t, handler, "BOUND", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	processAllPending(t, database, embedder)
	RefreshEverySearchTermStats(context.Background(), database.Pool)

	sets := len(searchStatementsByKinds)
	texts, keywordTexts := map[string]string{}, map[string]bool{}
	want := 0
	for set := range searchKinds(sets) {
		keywordTexts[set.statements().keyword] = true
		fields := set.statements().fields()
		want += len(fields)
		if set != searchNoKind && set|searchMeaningUnindexedKinds == searchNoKind {
			want -= 2
		}
		for _, field := range fields {
			if _, named := texts[field.text]; !named {
				texts[field.text] = searchSetStatementName(set, field.name)
			}
		}
	}
	if len(texts) != want {
		t.Fatalf("the %d sets of kinds build %d distinct texts, want %d: a text two statements share is counted for one of them alone",
			sets, len(texts), want)
	}
	reads := map[string]string{}
	for set := range searchKinds(sets) {
		for path := range searchBM25Paths {
			if read := set.statements().bm25Read[path]; reads[read] == "" {
				reads[read] = searchSetStatementName(set, fmt.Sprintf("bm25Read on path %d", path))
			}
		}
	}
	if want := (sets - 1) * int(searchBM25Paths); len(reads) != want {
		t.Fatalf("the %d sets of kinds build %d distinct bm25 reads, want %d: every set's on each path but searchNoKind's, which are set 0's",
			sets, len(reads), want)
	}
	counts, countOf := map[string]string{}, map[string]string{}
	for set := range searchKinds(sets) {
		own := set.statements()
		for path := range searchBM25Paths {
			countOf[own.bm25Read[path]] = own.bm25Count
		}
		if counts[own.bm25Count] == "" {
			counts[own.bm25Count] = searchSetStatementName(set, "bm25Count")
		}
	}
	if len(counts) != sets-1 || counts[""] != "" {
		t.Fatalf("the %d sets of kinds build %d distinct counts (%v), want %d: every set's but searchNoKind's, which is set 0's, none empty",
			sets, len(counts), slices.Collect(maps.Values(counts)), sets-1)
	}

	type searchServer struct {
		handler    http.Handler
		deps       Deps
		statements *backendStatements
	}
	const searchServerLimit = 4
	servers := []searchServer{{handler, deps, statements}}
	for len(servers) < min(searchServerLimit, runtime.GOMAXPROCS(0)) {
		recorded := &backendStatements{}
		handler, _, deps := newTestServer(t, testServerOptions{store: database, embedder: embedder, tracer: recorded})
		servers = append(servers, searchServer{handler, deps, recorded})
	}

	over := func(path string, query url.Values) func(*testing.T, searchServer) displaymodel.SearchResponse {
		return func(t *testing.T, on searchServer) displaymodel.SearchResponse {
			t.Helper()
			return searchResponseOn(t, on.handler, path, query.Encode())
		}
	}
	direct := func(parameters searchParameters) func(*testing.T, searchServer) displaymodel.SearchResponse {
		return func(t *testing.T, on searchServer) displaymodel.SearchResponse {
			t.Helper()
			served := directServer(on.deps)
			response, err := served.runSearch(withHeldViewer(context.Background(), parameters.viewer), directSearchOrigin(), parameters)
			served.detached.Wait()
			if err != nil {
				t.Fatalf("run the search %+v: %v", parameters, err)
			}
			return response
		}
	}
	type searchShape struct {
		name      string
		search    func(*testing.T, searchServer) displaymodel.SearchResponse
		statement string
		read      string
		degraded  bool
	}
	every := searchKinds(0).statements()
	wide, narrow := every.bm25Read[searchBM25Wide], every.bm25Read[searchBM25Narrow]
	shapes := []searchShape{
		{"keyword, keywords only", over("/api/v1/search/results",
			url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}}), every.keyword, wide, false},
		{"keyword, degraded because no embedder answered", over("/api/v1/search",
			url.Values{"q": {degradedQuery}}), every.keyword, wide, true},
		{"meaning, every project", over("/api/v1/search",
			url.Values{"q": {"lighthouse"}}), every.meaningEvery, wide, false},
		{"meaning, one project", over("/api/v1/search",
			url.Values{"q": {"lighthouse"}, "project": {"BOUND"}}), every.meaningScoped, narrow, false},
		{"meaning, joined for a filtered search", over("/api/v1/search/results",
			url.Values{"q": {"lighthouse"}, "author": {"alice"}}), every.meaningJoined, narrow, false},
		{"keyword, any word", over("/api/v1/search/results",
			url.Values{"q": {anyWordQuery}, "keywords_only": {"true"}}), every.keyword, wide, false},
		{"meaning, any word", over("/api/v1/search",
			url.Values{"q": {anyWordQuery}}), every.meaningEvery, wide, false},
	}
	for set := range searchKinds(sets) {
		own := set.statements()
		wide, narrow := own.bm25Read[searchBM25Wide], own.bm25Read[searchBM25Narrow]
		if set == searchNoKind {
			every := searchParameters{text: "lighthouse", kinds: set, limit: searchDefaultLimit, viewer: everyProjectViewer}
			keywords, scoped, joined := every, every, every
			keywords.keywordsOnly, scoped.project, joined.author = true, "BOUND", "alice"
			name := fmt.Sprintf("set %d, every kind left out, which no request names", set)
			shapes = append(shapes,
				searchShape{name + ", keyword, keywords only", direct(keywords), own.keyword, wide, false},
				searchShape{name + ", meaning, every project", direct(every), own.meaningEvery, wide, false},
				searchShape{name + ", meaning, one project", direct(scoped), own.meaningScoped, narrow, false},
				searchShape{name + ", meaning, joined for a filtered search", direct(joined), own.meaningJoined, narrow, false},
			)
			continue
		}
		kinds := searchKindsAsked(set)
		query := func(more url.Values) url.Values {
			more["q"], more["kind"] = []string{"lighthouse"}, kinds
			return more
		}
		name := fmt.Sprintf("set %d, kind %s", set, strings.Join(kinds, " and "))
		shapes = append(shapes,
			searchShape{name + ", keyword, keywords only",
				over("/api/v1/search/results", query(url.Values{"keywords_only": {"true"}})), own.keyword, wide, false},
			searchShape{name + ", meaning, every project",
				over("/api/v1/search", query(url.Values{})), own.meaningEvery, wide, false},
			searchShape{name + ", meaning, one project",
				over("/api/v1/search", query(url.Values{"project": {"BOUND"}})), own.meaningScoped, narrow, false},
			searchShape{name + ", meaning, joined for a filtered search",
				over("/api/v1/search/results", query(url.Values{"author": {"alice"}})), own.meaningJoined, narrow, false},
		)
	}

	var coveredMu sync.Mutex
	covered := map[string]bool{}
	run := func(on searchServer, shape searchShape) {
		t.Run(shape.name, func(t *testing.T) {
			mark := len(on.statements.statements())
			response := shape.search(t, on)
			if (response.Degraded != "") != shape.degraded {
				t.Fatalf("the search answered degraded=%q, want degraded %v: the fixture no longer reaches this shape",
					response.Degraded, shape.degraded)
			}
			if strings.HasSuffix(shape.name, ", any word") && !slices.ContainsFunc(response.Results, func(hit displaymodel.SearchResult) bool {
				return hit.Kind == "issue" && hit.ID == issue.Key
			}) {
				t.Fatalf("the any-word search did not find issue %s: %+v", issue.Key, response.Results)
			}
			seen := on.statements.statements()
			ran := map[string]int{}
			readAt, countAt := -1, -1
			opensWithTimeLeft := shape.degraded || !keywordTexts[shape.statement]
			for at := mark; at < len(seen); at++ {
				name, ok := texts[seen[at].sql]
				if !ok {
					if name, ok = reads[seen[at].sql]; ok {
						readAt = at
					} else if name, ok = counts[seen[at].sql]; ok {
						countAt = at
					} else {
						continue
					}
				}
				ran[name]++
				if why := unboundedBecause(seen, at, false, opensWithTimeLeft, searchBoundSetting, searchClientConnectionCheck); why != "" {
					t.Errorf("%s, run %d of this search: %s", name, ran[name], why)
				} else {
					coveredMu.Lock()
					covered[name] = true
					coveredMu.Unlock()
				}
				var why string
				switch {
				case counts[seen[at].sql] != "":
					why = boundLeftBetween(seen, readAt, at, searchReadName)
				case seen[at].sql == shape.statement:
					why = boundLeftBetween(seen, countAt, at, searchCountName)
				}
				if why != "" {
					t.Errorf("%s, run %d of this search: %s", name, ran[name], why)
				}
			}
			if want := map[string]int{texts[shape.statement]: 1, reads[shape.read]: 1, counts[countOf[shape.read]]: 1}; !maps.Equal(ran, want) {
				t.Fatalf("the search ran %v of search's %d statements, %d reads and %d counts, want %v", ran, len(texts), len(reads), len(counts), want)
			}
		})
	}
	next := make(chan searchShape, len(shapes))
	for _, shape := range shapes {
		next <- shape
	}
	close(next)
	var searching sync.WaitGroup
	for _, on := range servers {
		searching.Go(func() {
			for shape := range next {
				run(on, shape)
			}
		})
	}
	searching.Wait()
	for set := range searchKinds(sets) {
		for _, field := range set.statements().fields() {
			if name := texts[field.text]; !covered[name] {
				t.Errorf("%s (%s) ran inside its bounded transaction in none of this test's searches, so nothing here holds it to its bound",
					searchSetStatementName(set, field.name), name)
			}
		}
	}
	for _, name := range slices.Concat(slices.Collect(maps.Values(reads)), slices.Collect(maps.Values(counts))) {
		if !covered[name] {
			t.Errorf("%s ran inside its bounded transaction in none of this test's searches, so nothing here holds it to its bound", name)
		}
	}
}

func boundLeftBetween(seen []backendStatement, fromAt, at int, from string) string {
	const prefix = "set local statement_timeout = "
	if fromAt < 0 {
		return "the statement ran before " + from + ", whose answer it takes"
	}
	pid := seen[at].pid
	if seen[fromAt].pid != pid {
		return fmt.Sprintf("%s ran on backend %d and the statement on %d", from, seen[fromAt].pid, pid)
	}
	var settings []string
	for between := fromAt + 1; between < at; between++ {
		if seen[between].pid != pid {
			continue
		}
		for _, part := range strings.Split(seen[between].sql, "; ") {
			if part = strings.TrimSpace(part); strings.HasPrefix(part, prefix) {
				settings = append(settings, part)
			}
		}
	}
	if len(settings) == 0 {
		return fmt.Sprintf("the transaction ran no statement_timeout between %s and the statement, want one of what %s left of the bound", from, from)
	}
	before := SearchStatementBound.Milliseconds()
	for _, setting := range settings {
		left, err := strconv.ParseInt(strings.TrimPrefix(setting, prefix), 10, 64)
		if err != nil || left < 1 || left >= before {
			return fmt.Sprintf("the transaction ran %q between %s and the statement, want each statement_timeout 1 to %d ms, the bound less the time spent, and none longer than the one before it", settings, from, SearchStatementBound.Milliseconds()-1)
		}
		before = left + 1
	}
	return ""
}

// A search at a cut runs its statements in transactions beginKeywordRead and beginMeaningRead open,
// under its bound and the same connection check as a search of the present. The
// keyword scan's bound is the server's 15 s, and the meaning scan's 9 s, the 15 s less the 6 s a
// search at a cut keeps for the keyword statement its meaning timeout falls back to
// (searchBoundsAtACut). At a cut the decorator refuses the list of statements beginSearchScan
// sends the settings in at the present (asof.Bind), so it sends each of them in an Exec of its own
// there: a scan whose settings went in one Exec would fail to begin here. Each scan is begun on a
// context that carries a cut, and the bound and the check are read with `show` inside it, and
// the server's own defaults on the pool after
// it: every setting is local to the transaction.
func TestSearchScansAtACutApplyTheBoundAndTheConnectionCheck(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	defaultTimeout, defaultCheck := showSearchScanSettings(t, database.Pool, "before the scans at a cut")
	if defaultTimeout == "15s" || defaultCheck == "1s" {
		t.Fatalf("statement_timeout = %q and client_connection_check_interval = %q on the pool before any scan, "+
			"want defaults other than the scan's, or this test reads nothing", defaultTimeout, defaultCheck)
	}
	cut := databaseCut(t, database)
	atCut := asof.WithCut(context.Background(), cut)
	cutSearch := searchParameters{text: "orrery", project: "ORRERY", limit: searchDefaultLimit, viewer: everyProjectViewer,
		versions: &store.TextVersions{Cut: cut.Time()}}
	served := directServer(deps)
	for _, scan := range []struct {
		name  string
		begin func(context.Context) (pgx.Tx, error)
		bound string
	}{
		{"keyword", func(ctx context.Context) (pgx.Tx, error) {
			return served.beginKeywordRead(ctx, cutSearch, searchStatementBound)
		}, "15s"},
		{"meaning", func(ctx context.Context) (pgx.Tx, error) {
			bound, _ := served.searchBounds(ctx)
			return served.beginMeaningRead(ctx, cutSearch, bound)
		}, "9s"},
	} {
		t.Run(scan.name, func(t *testing.T) {
			tx, err := scan.begin(atCut)
			if err != nil {
				t.Fatalf("begin the %s scan at a cut: %v", scan.name, err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if timeout, check := showSearchScanSettings(t, tx, "inside the "+scan.name+" scan at a cut"); timeout != scan.bound || check != "1s" {
				t.Fatalf("statement_timeout = %q and client_connection_check_interval = %q in the %s statement's "+
					"transaction at a cut, want %s and 1s", timeout, check, scan.name, scan.bound)
			}
			if err := tx.Rollback(context.Background()); err != nil {
				t.Fatalf("roll the %s transaction at a cut back: %v", scan.name, err)
			}
			if timeout, check := showSearchScanSettings(t, database.Pool, "after the "+scan.name+" scan at a cut"); timeout != defaultTimeout || check != defaultCheck {
				t.Fatalf("statement_timeout = %q and client_connection_check_interval = %q outside the %s transaction at a cut, "+
					"want the defaults %q and %q: `set local` must not follow a pooled connection to the next request",
					timeout, check, scan.name, defaultTimeout, defaultCheck)
			}
		})
	}
}

// The search route reports a statement at a cut the server ended as it reports one of the present
// (TestSearchReportsAKeywordStatementTheServerEnded, TestSearchReportsAMeaningStatementTheServerEnded):
// 503 SEARCH_TIMEOUT, naming the bound of the statement that ran out, and no result. A search at a
// cut runs its keyword statement (searchAsOfQuery) and its meaning statement
// (searchAsOfMeaningQuery) in transactions beginKeywordRead and beginMeaningRead open, under
// the server's bound, which a meaning statement at a cut shares with the keyword statement its
// timeout falls back to (searchBoundsAtACut). At this test's 1 ms bound each share is 500 µs: the
// meaning statement runs under 1 ms, the least statement_timeout store.StatementTimeout sends,
// and the 503 names that 1 ms; the fallback gets 500 µs, under the 1 ms
// runMeaningSearchWithFallback needs to try one, so no fallback runs and the meaning searches
// answer the timeout without one. It holds on each path that runs one of them - keywords only,
// keywords because no embedder answered, and meaning - for the statement built for a search that
// ranks first and for the one built for a search that reads whole (a search narrowed by its
// author), and for a search naming the issue's kind. Each search is first answered at the cut on
// this server, so the 503 after it is the statement the server ended and not a broken fixture.
//
// The bounded search runs while a table its statement reads is held: message_blocks for the
// keyword statement at a cut, whose page read names it (searchPageAndTailReading) as the present
// one's does (holdKeywordStatements), and embeddings for the meaning one (holdMeaningStatements).
// Nothing a search at a cut reads before its statement reads either: the reach of the keyword
// table (store.TextVersionsAt), the key lookup and the numnode check read neither.
func TestSearchReportsAStatementAtACutTheServerEnded(t *testing.T) {
	t.Parallel()
	const title, spec = "Quillmotor gearbox maintenance", "Routine upkeep notes."
	embedder := refusingQueryEmbedder{
		fakeEmbedder: &fakeEmbedder{vectors: map[string][]float32{
			issueEmbeddingText(title, spec): angledVector(0.9, 2),
			searchAtCutQuery:                queryVector(),
		}},
		refused: "quillmotor",
	}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "CUTBOUND", title, spec)
	processAllPending(t, database, embedder)
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	fillTextVersionsPast(t, database, cut)

	for _, search := range []struct {
		name, path, query string
		meaning, degraded bool
	}{
		{"keyword, keywords only", "/api/v1/search/results", "q=quillmotor&keywords_only=true", false, false},
		{"keyword, keywords only, kind issue", "/api/v1/search/results", "q=quillmotor&keywords_only=true&kind=issue", false, false},
		{"keyword, keywords only, reading whole for its author", "/api/v1/search/results", "q=quillmotor&keywords_only=true&author=alice", false, false},
		{"keyword, degraded because no embedder answered", "/api/v1/search", "q=quillmotor", false, true},
		{"meaning", "/api/v1/search", "q=" + searchAtCutQuery, true, false},
		{"meaning, kind issue", "/api/v1/search", "q=" + searchAtCutQuery + "&kind=issue", true, false},
		{"meaning, reading whole for its author", "/api/v1/search/results", "q=" + searchAtCutQuery + "&author=alice", true, false},
		{"meaning, naming the project", "/api/v1/search", "q=" + searchAtCutQuery + "&project=CUTBOUND", true, false},
	} {
		t.Run(search.name, func(t *testing.T) {
			query := search.query + "&" + url.Values{asOfParameter: {cut.String()}}.Encode()
			healthy := searchBeforeTheBinaryDeadline(t, handler, aliceSearch(context.Background(), search.path, query))
			if healthy.Code != http.StatusOK || healthy.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
				t.Fatalf("search at the cut before the bound was shortened: status=%d %s=%q body=%s, want 200 at the cut %s",
					healthy.Code, contracts.DispatchAsOfHeader, healthy.Header().Get(contracts.DispatchAsOfHeader), healthy.Body.String(), cut)
			}
			answer := decodeBody[displaymodel.SearchResponse](t, healthy)
			if (answer.Degraded != "") != search.degraded || len(answer.Results) != 1 || answer.Results[0].ID != issue.Key {
				t.Fatalf("search at the cut before the bound was shortened = %+v, want the issue %s, degraded %v",
					answer, issue.Key, search.degraded)
			}

			const bound = time.Millisecond
			endSearchStatementsAt(t, served, bound)
			hold := holdKeywordStatements
			if search.meaning {
				hold = holdMeaningStatements
			}
			release := hold(t, database)
			ended := searchBeforeTheBinaryDeadline(t, handler, aliceSearch(context.Background(), search.path, query))
			release()
			requireSearchTimedOut(t, ended, bound, issue.Key)
		})
	}
}

// A search at a cut whose meaning statement the server ends answers its keyword hits at the cut,
// marked meaning_timeout, within its bound. The meaning statement at a cut runs under its share
// of the bound and leaves the keyword statement at the cut the rest (searchBoundsAtACut).
//
// The bound here is production's keyword budget and 100 ms for the meaning statement
// (splitSearchStatementsAtACut), and the search runs while embeddings is held
// (holdMeaningStatements), so its meaning statement cannot answer before its 100 ms end it. The
// request's context ends at the bound, as a caller that waits the bound and no longer: a meaning
// statement that held the whole bound leaves its fallback no time, and that search answers no hit.
//
// One word is held by a comment whose text held it at the cut, by a comment written after the
// cut, and by a comment whose edit after the cut added it. The present finds all three by it, and
// the search at the cut answers the first alone: its keyword hits are the text at the cut.
func TestASearchAtACutWhoseMeaningStatementEndsAnswersItsKeywordHitsAtTheCutWithinItsBound(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "CUTFB", "Tend the herb garden", "The gardener's notes.")
	then := w.comment(t, "The marigold bed needs water.")
	changed := w.comment(t, "The basil bed needs shade.")
	cut := w.cut(t)
	time.Sleep(5 * time.Millisecond)
	written := w.comment(t, "A second marigold bed went in by the gate.")
	w.edit(t, "/api/v1/comments/"+changed, "The basil and marigold beds need shade.")
	w.fill(t, cut)

	now := searchAnswer{SearchResponse: w.searchNow(t, keywords("marigold"))}
	for _, id := range []string{then, written, changed} {
		if now.hit("comment", id) == nil {
			t.Fatalf("the present search for \"marigold\" misses the comment %s, which holds it now: %+v", id, now.Results)
		}
	}
	if healthy := w.searchAt(t, meaning("marigold"), cut); healthy.Degraded != "" || healthy.hit("comment", then) == nil {
		t.Fatalf("the search at the cut before its meaning statement was held = %+v (degraded %q), want the comment %s unmarked",
			healthy.Results, healthy.Degraded, then)
	}

	splitSearchStatementsAtACut(t, w.served, 100*time.Millisecond, searchKeywordBudgetAtACut)
	release := holdMeaningStatements(t, w.database)
	ctx, cancel := context.WithTimeout(t.Context(), w.served.statementBound())
	defer cancel()
	query := url.Values{"q": {"marigold"}, asOfParameter: {cut.String()}}.Encode()
	answered := searchBeforeTheBinaryDeadline(t, w.handler, aliceSearch(ctx, "/api/v1/search/results", query))
	release()
	if answered.Code != http.StatusOK || answered.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("the search at the cut whose meaning statement the server ended, by a caller that waits its %s bound: "+
			"status=%d %s=%q body=%s, want 200 at the cut %s", w.served.statementBound(), answered.Code,
			contracts.DispatchAsOfHeader, answered.Header().Get(contracts.DispatchAsOfHeader), answered.Body.String(), cut)
	}
	at := searchAnswer{SearchResponse: decodeBody[displaymodel.SearchResponse](t, answered)}
	if at.Degraded != contracts.SearchDegradedMeaningTimeout {
		t.Errorf("the search at the cut whose meaning statement the server ended is marked %q, want %q",
			at.Degraded, contracts.SearchDegradedMeaningTimeout)
	}
	if at.hit("comment", then) == nil {
		t.Errorf("the search at the cut misses the comment %s, whose text at the cut holds \"marigold\": %+v", then, at.Results)
	}
	for _, id := range []string{written, changed} {
		if at.hit("comment", id) != nil {
			t.Errorf("the search at the cut finds the comment %s, which holds \"marigold\" only after the cut: %+v", id, at.Results)
		}
	}
}

const keywordStatementAtACutHeld = 3 * time.Second

// A search at a cut gives the keyword statement its meaning timeout falls back to its own budget,
// searchKeywordBudgetAtACut, which outlasts a keyword statement at a cut that takes seconds, as
// production's did. The control runs the same search through the same code with the budget set
// to the 1 s a search of the present gives its fallback (searchTimeoutFallbackBudget), and that
// fallback is cut off: the search answers 503 SEARCH_TIMEOUT, naming the 100 ms bound of the
// meaning statement that ran out, since the fallback after it failed.
//
// The keyword statement is made slow by a lock rather than by data. Each row holds embeddings
// (holdMeaningStatements), so its meaning statement waits until its 100 ms end it, and
// message_blocks (holdKeywordStatements), which the keyword statement at a cut names in its page
// read (searchPageAndTailReading), so the fallback's statement waits too. Once Postgres shows the
// backend that runs that statement waiting on a lock, the row holds message_blocks
// keywordStatementAtACutHeld longer, or until the search answers, and then lets it go. The
// statement is told by its text, bound to the cut as the decorator sends it, and its backend by the
// tracer (statementTrace); a keywords-only search at the cut shows the text is the one the
// fallback runs.
// If this test fails because it is brittle, delete it.
func TestASearchAtACutGivesItsKeywordFallbackTheSecondsOneSecondCutsOff(t *testing.T) {
	t.Parallel()
	production := searchKeywordBudgetAtACut
	if keywordStatementAtACutHeld <= searchTimeoutFallbackBudget || keywordStatementAtACutHeld >= production {
		t.Fatalf("the keyword statement is held %s, want longer than the present's %s budget and shorter than a cut's %s",
			keywordStatementAtACutHeld, searchTimeoutFallbackBudget, production)
	}
	trace := &statementTrace{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: trace}, "CUTSLOW", "Tend the herb garden", "The gardener's notes.")
	comment := w.comment(t, "The marigold bed needs water.")
	cut := w.cut(t)
	w.fill(t, cut)
	keywordAtTheCut, err := asof.Bind(searchAsOfQuery(store.TextVersions{Cut: cut.Time()}, true, searchKinds(0)), cut)
	if err != nil {
		t.Fatalf("bind the keyword statement to the cut: %v", err)
	}
	mark := len(trace.recorded())
	if keywordsOnly := w.searchAt(t, keywords("marigold"), cut); keywordsOnly.hit("comment", comment) == nil {
		t.Fatalf("the keywords-only search at the cut misses the comment %s: %+v", comment, keywordsOnly.Results)
	}
	if statementTraceAt(trace.recorded()[mark:], keywordAtTheCut, false) < 0 {
		t.Fatalf("the keywords-only search at the cut ran no statement of the text this test waits on")
	}
	if healthy := w.searchAt(t, meaning("marigold"), cut); healthy.Degraded != "" || healthy.hit("comment", comment) == nil {
		t.Fatalf("the search at the cut while nothing is held = %+v (degraded %q), want the comment %s unmarked",
			healthy.Results, healthy.Degraded, comment)
	}
	query := url.Values{"q": {"marigold"}, asOfParameter: {cut.String()}}.Encode()

	const meaningBound = 100 * time.Millisecond
	for _, row := range []struct {
		name   string
		budget time.Duration
		marked bool
	}{
		{"the budget of a search at a cut", production, true},
		{"the 1 s budget of a search of the present", searchTimeoutFallbackBudget, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			splitSearchStatementsAtACut(t, w.served, meaningBound, row.budget)
			releaseMeaning := holdMeaningStatements(t, w.database)
			releaseKeyword := holdKeywordStatements(t, w.database)
			mark := len(trace.recorded())
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				recorder := httptest.NewRecorder()
				w.handler.ServeHTTP(recorder, aliceSearch(context.Background(), "/api/v1/search/results", query))
				answered <- recorder
			}()
			_, answer := statementWaitsOrSearchAnswers(t, w.database, trace, mark, keywordAtTheCut, answered)
			answer = holdWaitingKeywordStatement(t, answer, answered, keywordStatementAtACutHeld, releaseKeyword, "the search at the cut to answer")
			releaseMeaning()
			if !row.marked {
				requireSearchTimedOut(t, answer, meaningBound, comment)
				return
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("the search at the cut whose keyword statement waited %s: status=%d body=%s, want 200",
					keywordStatementAtACutHeld, answer.Code, answer.Body.String())
			}
			at := searchAnswer{SearchResponse: decodeBody[displaymodel.SearchResponse](t, answer)}
			if at.Degraded != contracts.SearchDegradedMeaningTimeout || at.hit("comment", comment) == nil {
				t.Fatalf("the search at the cut whose keyword statement waited %s = %+v (degraded %q), want the comment %s marked %q",
					keywordStatementAtACutHeld, at.Results, at.Degraded, comment, contracts.SearchDegradedMeaningTimeout)
			}
		})
	}
}

func statementWaitsOrSearchAnswers(t *testing.T, database *store.Store, trace *statementTrace, mark int,
	sql string, answered <-chan *httptest.ResponseRecorder,
) (uint32, *httptest.ResponseRecorder) {
	t.Helper()
	var pid uint32
	var answer *httptest.ResponseRecorder
	testwait.Until(t, "the statement to wait on a lock, or the search to answer", func() (string, bool) {
		select {
		case answer = <-answered:
			return "the search answered", true
		default:
		}
		events := trace.recorded()[mark:]
		at := statementTraceAt(events, sql, false)
		if at < 0 {
			return "it has not begun", false
		}
		pid = events[at].pid
		state, waiting := searchBackendState(t, database, pid)
		return fmt.Sprintf("backend %d runs it, %s, waiting on a lock: %t", pid, state, waiting), waiting
	})
	return pid, answer
}

func endHeldMeaningStatement(t *testing.T, database *store.Store, trace *statementTrace, mark int,
	meaning, keyword string, hedged bool, answered <-chan *httptest.ResponseRecorder,
) {
	t.Helper()
	pid, early := statementWaitsOrSearchAnswers(t, database, trace, mark, meaning, answered)
	if early != nil {
		t.Fatalf("the search answered %d %s before its meaning statement waited on embeddings", early.Code, early.Body.String())
	}
	if hedged {
		testwait.Until(t, "the keyword statement the hedge started to answer beside the held meaning statement", func() (string, bool) {
			return "it has not answered", statementTraceAt(trace.recorded()[mark:], keyword, true) >= 0
		})
	}
	var cancelled bool
	if err := database.Pool.QueryRow(t.Context(), `select pg_cancel_backend($1)`, int64(pid)).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("cancel the meaning statement on backend %d: cancelled %t, %v", pid, cancelled, err)
	}
}

func holdWaitingKeywordStatement(t *testing.T, answer *httptest.ResponseRecorder, answered <-chan *httptest.ResponseRecorder,
	held time.Duration, release func(), what string,
) *httptest.ResponseRecorder {
	t.Helper()
	if answer == nil {
		select {
		case answer = <-answered:
		case <-time.After(held):
		}
	}
	release()
	if answer == nil {
		answer = testwait.Receive(t, what, answered)
	}
	return answer
}

type statementTraceEvent struct {
	ended bool
	pid   uint32
	sql   string
	err   error
}

// String is the event as a failure prints it: its text cut to its first 60 characters, since a
// search statement runs to kilobytes.
func (e statementTraceEvent) String() string {
	what, text := "start", strings.Join(strings.Fields(e.sql), " ")
	if e.ended {
		what = "end"
	}
	if len(text) > 60 {
		text = text[:60] + "…"
	}
	if e.err != nil {
		return fmt.Sprintf("%s on %d of %q: %v", what, e.pid, text, e.err)
	}
	return fmt.Sprintf("%s on %d of %q", what, e.pid, text)
}

type statementTraceKey struct{}

type statementTraceHold struct {
	arrived, gate chan struct{}
	arrive, open  sync.Once
	first         uint32
}

func newStatementTraceHold(t *testing.T) *statementTraceHold {
	hold := &statementTraceHold{arrived: make(chan struct{}), gate: make(chan struct{})}
	testcleanup.Add(t, hold.release)
	return hold
}

func (h *statementTraceHold) reached() <-chan struct{} { return h.arrived }

func (h *statementTraceHold) firstBackend() uint32 {
	<-h.arrived
	return h.first
}

func (h *statementTraceHold) wait(pid uint32) {
	h.arrive.Do(func() {
		h.first = pid
		close(h.arrived)
	})
	<-h.gate
}

func (h *statementTraceHold) release() { h.open.Do(func() { close(h.gate) }) }

type statementTrace struct {
	mu         sync.Mutex
	events     []statementTraceEvent
	starts     map[string]*statementTraceHold
	bounds     map[string]time.Duration
	rollbacks  map[string]*statementTraceHold
	rollbackOf map[uint32]*statementTraceHold
}

func (s *statementTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	started := statementTraceEvent{pid: conn.PgConn().PID(), sql: data.SQL}
	s.mu.Lock()
	hold := s.starts[data.SQL]
	bound, bounded := s.bounds[data.SQL]
	if rollback := s.rollbacks[data.SQL]; rollback != nil {
		s.rollbackOf[started.pid] = rollback
	}
	s.mu.Unlock()
	if hold != nil {
		hold.wait(started.pid)
	}
	if bounded {
		_, _ = conn.Exec(ctx, store.StatementTimeoutSetting(bound))
	}
	s.mu.Lock()
	s.events = append(s.events, started)
	s.mu.Unlock()
	return context.WithValue(ctx, statementTraceKey{}, started)
}

func (s *statementTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	started, _ := ctx.Value(statementTraceKey{}).(statementTraceEvent)
	var hold *statementTraceHold
	if strings.EqualFold(strings.TrimSpace(started.sql), "rollback") {
		s.mu.Lock()
		hold = s.rollbackOf[started.pid]
		delete(s.rollbackOf, started.pid)
		s.mu.Unlock()
	}
	if hold != nil {
		hold.wait(started.pid)
	}
	s.mu.Lock()
	s.events = append(s.events, statementTraceEvent{ended: true, pid: started.pid, sql: started.sql, err: data.Err})
	s.mu.Unlock()
}

func (s *statementTrace) holdStart(t *testing.T, sql string) *statementTraceHold {
	t.Helper()
	hold := newStatementTraceHold(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starts == nil {
		s.starts = map[string]*statementTraceHold{}
	}
	s.starts[sql] = hold
	return hold
}

func (s *statementTrace) boundStart(sql string, bound time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bounds == nil {
		s.bounds = map[string]time.Duration{}
	}
	s.bounds[sql] = bound
}

func (s *statementTrace) holdRollbackAfter(t *testing.T, sql string) *statementTraceHold {
	t.Helper()
	hold := newStatementTraceHold(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rollbacks == nil {
		s.rollbacks, s.rollbackOf = map[string]*statementTraceHold{}, map[uint32]*statementTraceHold{}
	}
	s.rollbacks[sql] = hold
	return hold
}

func (s *statementTrace) recorded() []statementTraceEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

func statementTraceAt(events []statementTraceEvent, sql string, ended bool) int {
	return slices.IndexFunc(events, func(event statementTraceEvent) bool { return event.sql == sql && event.ended == ended })
}

func searchTimeoutBefore(events []statementTraceEvent, at int) (time.Duration, bool) {
	const setting = "set local statement_timeout = "
	for earlier := at - 1; earlier >= 0; earlier-- {
		event := events[earlier]
		if event.ended || event.pid != events[at].pid {
			continue
		}
		if searchTransactionBegins(event.sql) {
			return 0, false
		}
		if !strings.HasPrefix(event.sql, setting) {
			continue
		}
		milliseconds, _, _ := strings.Cut(strings.TrimPrefix(event.sql, setting), ";")
		value, err := strconv.ParseInt(milliseconds, 10, 64)
		return time.Duration(value) * time.Millisecond, err == nil
	}
	return 0, false
}

func overriddenStatementBound(t *testing.T, events []statementTraceEvent, setting string, pid uint32) int {
	t.Helper()
	at, sent := -1, 0
	for i, event := range events {
		if !event.ended && event.sql == setting {
			at, sent = i, sent+1
		}
	}
	if sent != 1 {
		t.Fatalf("the test's %q was sent %d times, want once, before the meaning statement", setting, sent)
	}
	if events[at].pid != pid {
		t.Fatalf("the test's %q went to backend %d, want the meaning statement's, %d", setting, events[at].pid, pid)
	}
	return at
}

func searchBackendState(t *testing.T, database *store.Store, pid uint32) (state string, waiting bool) {
	t.Helper()
	err := database.Pool.QueryRow(context.Background(), `
		select case when $1 = pg_backend_pid() then 'reading'
		            else coalesce((select coalesce(state, '') from pg_stat_activity where datname = current_database() and pid = $1), 'gone') end,
		       exists (select from pg_stat_activity where datname = current_database() and pid = $1 and pid <> pg_backend_pid() and `+lockwaittest.Waiting+`)`,
		int64(pid)).Scan(&state, &waiting)
	if err != nil {
		t.Fatalf("read backend %d in pg_stat_activity: %v", pid, err)
	}
	return state, waiting
}

const hedgeQuery = "navigation"

type hedgeWorld struct {
	handler  http.Handler
	database *store.Store
	served   *server
	trace    *statementTrace
	issue    string
}

func newHedgeWorld(t *testing.T, hedgeAfter time.Duration) *hedgeWorld {
	t.Helper()
	return newHedgeWorldOn(t, hedgeAfter, nil)
}

func newHedgeWorldOn(t *testing.T, hedgeAfter time.Duration, serverClock clock.Clock) *hedgeWorld {
	t.Helper()
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		hedgeQuery:                      queryVector(),
	}}
	trace := &statementTrace{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, tracer: trace, searchHedgeAfter: hedgeAfter, clock: serverClock})
	issue := createInteractionIssue(t, handler, "HEDGE", title, spec)
	processAllPending(t, database, embedder)
	return &hedgeWorld{handler: handler, database: database, served: served, trace: trace, issue: issue.Key}
}

func hedgeStatements() (meaning, keyword string) {
	statements := searchKinds(0).statements()
	return statements.meaningEvery, statements.keyword
}

func (w *hedgeWorld) search(ctx context.Context) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		w.handler.ServeHTTP(recorder, aliceSearch(ctx, "/api/v1/search", "q="+hedgeQuery))
		answered <- recorder
	}()
	return answered
}

func requireSearchAnswered(t *testing.T, answer *httptest.ResponseRecorder, degraded, issue string) {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("the search answered %d %s, want 200", answer.Code, answer.Body.String())
	}
	result := decodeBody[displaymodel.SearchResponse](t, answer)
	found := slices.ContainsFunc(result.Results, func(hit displaymodel.SearchResult) bool { return hit.ID == issue })
	if result.Degraded != degraded || !found {
		t.Fatalf("the search answered degraded=%q results=%+v, want degraded %q and the issue %s", result.Degraded, result.Results, degraded, issue)
	}
}

// A hedged search of the present whose meaning statement runs past the hedge and past its bound
// answers its keyword hits, marked meaning_timeout, within its bound: the hedge started the keyword
// statement while the meaning statement still ran, in a transaction whose statement_timeout ends
// it by the meaning statement's bound, and the search answers once Postgres has ended the meaning
// statement, which the trace of the search's statements shows ended at its bound.
//
// The meaning statement is held (holdMeaningStatements), so its bound ends it; the keyword
// statement is not, and answers once the hedge sends it, milliseconds into the 1.9 s between the
// hedge and the bound. Without the hedge the keyword statement starts only after the meaning
// statement ended (TestASearchWithNoHedgeFallsBackAfterTheBound), which the order of the
// statements read here fails.
func TestAHedgedSearchWhoseMeaningStatementRunsOutAnswersItsKeywordHitsWithinItsBound(t *testing.T) {
	t.Parallel()
	const hedge, bound = 100 * time.Millisecond, 2 * time.Second
	w := newHedgeWorld(t, hedge)
	meaning, keyword := hedgeStatements()
	endSearchStatementsAt(t, w.served, time.Hour)
	w.trace.boundStart(meaning, bound)
	release := holdMeaningStatements(t, w.database)
	mark := len(w.trace.recorded())
	answer := searchBeforeTheBinaryDeadline(t, w.handler, aliceSearch(t.Context(), "/api/v1/search", "q="+hedgeQuery))
	events := w.trace.recorded()[mark:]
	meaningStarted, meaningEnded := statementTraceAt(events, meaning, false), statementTraceAt(events, meaning, true)
	if meaningStarted < 0 || meaningEnded < 0 || !searchStatementEnded(events[meaningEnded].err) {
		release()
		t.Fatalf("the search's meaning statement did not run until its bound ended it: %+v", events)
	}
	release()
	keywordStarted, keywordEnded := statementTraceAt(events, keyword, false), statementTraceAt(events, keyword, true)
	if keywordStarted < 0 || keywordStarted > meaningEnded {
		t.Fatalf("the keyword statement started at %d of the search's statements and the meaning statement ended at %d, "+
			"want the keyword statement started while the meaning statement still ran: %+v", keywordStarted, meaningEnded, events)
	}
	if keywordEnded < 0 || events[keywordEnded].err != nil {
		t.Fatalf("the keyword statement ended at %d of the search's statements, want it answered: %+v", keywordEnded, events)
	}
	requireSearchAnswered(t, answer, contracts.SearchDegradedMeaningTimeout, w.issue)
}

// A hedged search of the present whose meaning statement answers after the hedge has started the
// keyword statement, and before its bound, answers the full meaning answer, unmarked, and cancels
// the keyword statement: the backend that ran it, read in pg_stat_activity, no longer runs it.
//
// The meaning statement's answer is held from the search (statementTrace.holdRollbackAfter) once
// Postgres has run it and rolled its transaction back, so the search waits for it as for a slow
// statement while Postgres holds nothing of it. The keyword statement is held at its start
// (statementTrace.holdStart) until message_blocks, which its page read names, is held
// (holdKeywordStatements), and then waits on that lock, which is how the test sees in Postgres
// that the hedge started it. The meaning answer is then let go. The bound is an hour, so no bound
// ends either statement however long a loaded machine takes over these steps.
//
// The control row is the same search on a server that leaves the losing keyword read running
// (server.keepLosingKeywordRead): there the backend still waits on the lock once the search has
// answered, so a row that reads it stopped reads the cancel and not the test's own release.
func TestAHedgedSearchWhoseMeaningAnswersAfterTheHedgeAnswersInFullAndCancelsItsKeywordRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		keep bool
	}{
		{"the keyword read is cancelled", false},
		{"the control: the keyword read is left running", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newHedgeWorld(t, 100*time.Millisecond)
			w.served.keepLosingKeywordRead = row.keep
			meaning, keyword := hedgeStatements()
			hedgeAfter := w.served.deps.SearchHedgeAfter
			w.served.deps.SearchHedgeAfter = 0
			healthy := searchBeforeTheBinaryDeadline(t, w.handler, aliceSearch(t.Context(), "/api/v1/search", "q="+hedgeQuery))
			requireSearchAnswered(t, healthy, "", w.issue)
			w.served.deps.SearchHedgeAfter = hedgeAfter
			endSearchStatementsAt(t, w.served, time.Hour)

			answerHeld := w.trace.holdRollbackAfter(t, meaning)
			startHeld := w.trace.holdStart(t, keyword)
			mark := len(w.trace.recorded())
			answered := w.search(t.Context())
			testwait.Receive(t, "the meaning statement's transaction to end, its answer held from the search", answerHeld.reached())
			testwait.Receive(t, "the hedge to start the keyword statement", startHeld.reached())
			releaseKeyword := holdKeywordStatements(t, w.database)
			startHeld.release()
			pid, early := statementWaitsOrSearchAnswers(t, w.database, w.trace, mark, keyword, answered)
			if early != nil {
				t.Fatalf("the search answered %d %s before its meaning answer was let go", early.Code, early.Body.String())
			}
			answerHeld.release()
			answer := testwait.Receive(t, "the search to answer", answered)
			requireSearchAnswered(t, answer, "", w.issue)
			if row.keep {
				if state, waiting := searchBackendState(t, w.database, pid); state != "active" || !waiting {
					t.Errorf("the keyword statement's backend %d is %s (waiting on a lock: %t) once the search answered, with nothing to "+
						"cancel it, want it still waiting: a row that reads it stopped would read the test's release, not a cancel", pid, state, waiting)
				}
			} else {
				testwait.Until(t, "the cancelled keyword statement's backend to stop running it", func() (string, bool) {
					state, waiting := searchBackendState(t, w.database, pid)
					return fmt.Sprintf("backend %d is %s, waiting on a lock: %t", pid, state, waiting), state != "active"
				})
			}
			releaseKeyword()
		})
	}
}

const keywordStatementHeldPastTheFallback = 2 * time.Second

// A hedged search gives its keyword statement the time its bound has left after the hedge, which
// outlasts a keyword statement that takes seconds; the fallback after the bound gives it 1 s. The
// bound is the hedge plus 3 s, and both rows hold the meaning statement on embeddings
// (holdMeaningStatements).
//
// The hedged row runs on a server clock that only the test moves (clocktest.New), which the hedge
// and the keyword read's deadline are counted on, so no wall-clock margin decides it. Its meaning
// statement, and no other statement, runs under a bound of an hour (statementTrace.boundStart), so
// the test ends it rather than Postgres's real 3.1 s; the test first finds that the product set a
// statement_timeout above zero and at most the search's bound for that statement's transaction,
// and that the hour reached that statement alone. Its keyword statement is held before it is sent
// (statementTrace.holdStart). The test moves the clock to the hedge, finds the keyword read's
// deadline armed at the search's start plus the bound, and moves the clock
// keywordStatementHeldPastTheFallback further, the keyword statement still held and the deadline
// still armed. It then ends the meaning statement (pg_cancel_backend), as its bound would. Before
// it lets the keyword statement go, the search has not answered and the keyword read's
// transaction set a statement_timeout longer than keywordStatementHeldPastTheFallback; after, the
// search answers the keyword hits marked meaning_timeout. A hedge that fires late, or a read whose
// deadline is cut short, fails one of these.
//
// The control, a server with no hedge (Deps.SearchHedgeAfter unset) on the wall clock, holds its
// keyword statement on message_blocks (holdKeywordStatements) keywordStatementHeldPastTheFallback
// once Postgres shows it waiting, or until the search answers, cuts its 1 s fallback off and
// answers 503 SEARCH_TIMEOUT naming the meaning statement's bound.
//
// If this test fails because it is brittle, delete it.
func TestAHedgedSearchGivesItsKeywordStatementTheSecondsTheFallbackAfterTheBoundCutsOff(t *testing.T) {
	t.Parallel()
	const hedge = 100 * time.Millisecond
	bound := hedge + 3*time.Second
	if keywordStatementHeldPastTheFallback <= searchTimeoutFallbackBudget || keywordStatementHeldPastTheFallback >= bound-hedge {
		t.Fatalf("the keyword statement is held %s, want longer than the %s the fallback after the bound gives it and shorter than the %s the hedge leaves",
			keywordStatementHeldPastTheFallback, searchTimeoutFallbackBudget, bound-hedge)
	}
	meaning, keyword := hedgeStatements()
	t.Run("the hedge", func(t *testing.T) {
		fake := clocktest.New(time.Now())
		w := newHedgeWorldOn(t, hedge, fake)
		endSearchStatementsAt(t, w.served, bound)
		releaseMeaning := holdMeaningStatements(t, w.database)
		w.trace.boundStart(meaning, time.Hour)
		keywordHeld := w.trace.holdStart(t, keyword)
		mark := len(w.trace.recorded())
		start := fake.Now()
		answered := w.search(context.Background())
		meaningPID, early := statementWaitsOrSearchAnswers(t, w.database, w.trace, mark, meaning, answered)
		if early != nil {
			t.Fatalf("the search answered %d %s before its meaning statement waited on embeddings", early.Code, early.Body.String())
		}
		events := w.trace.recorded()[mark:]
		override := overriddenStatementBound(t, events, store.StatementTimeoutSetting(time.Hour), meaningPID)
		if product, set := searchTimeoutBefore(events, override); !set || product <= 0 || product > store.StatementTimeout(bound) {
			t.Fatalf("the hedged meaning statement's transaction set statement_timeout %s (set %t) before the test's hour, want more than zero and at most the search's %s bound",
				product, set, bound)
		}
		awaitArmedAt(t, fake, "the hedge", start.Add(hedge))
		fake.Advance(hedge)
		deadline := start.Add(bound)
		awaitArmedAt(t, fake, "the keyword read's deadline", deadline)
		testwait.Receive(t, "the hedge to start the keyword statement", keywordHeld.reached())
		fake.Advance(keywordStatementHeldPastTheFallback)
		if armed := fake.Armed(); !slices.ContainsFunc(armed, deadline.Equal) {
			t.Fatalf("the keyword read's deadline %s is not armed %s after the hedge, armed %v", deadline, keywordStatementHeldPastTheFallback, armed)
		}
		if ended := statementTraceAt(w.trace.recorded()[mark:], meaning, true); ended >= 0 {
			t.Fatal("the meaning statement ended before the test ended it")
		}
		var cancelled bool
		if err := w.database.Pool.QueryRow(t.Context(), `select pg_cancel_backend($1)`, int64(meaningPID)).Scan(&cancelled); err != nil || !cancelled {
			t.Fatalf("cancel the meaning statement on backend %d: cancelled %t, %v", meaningPID, cancelled, err)
		}
		testwait.Until(t, "the cancelled meaning statement to end", func() (string, bool) {
			return "it has not ended", statementTraceAt(w.trace.recorded()[mark:], meaning, true) >= 0
		})
		select {
		case answer := <-answered:
			t.Fatalf("the search answered %d %s while its keyword statement was held", answer.Code, answer.Body.String())
		default:
		}
		events = w.trace.recorded()[mark:]
		held := append(events, statementTraceEvent{pid: keywordHeld.firstBackend(), sql: keyword})
		if timeout, set := searchTimeoutBefore(held, len(events)); !set || timeout <= keywordStatementHeldPastTheFallback {
			t.Fatalf("the held keyword statement's transaction set statement_timeout %s (set %t), want longer than %s",
				timeout, set, keywordStatementHeldPastTheFallback)
		}
		keywordHeld.release()
		answer := testwait.Receive(t, "the search to answer", answered)
		releaseMeaning()
		requireSearchAnswered(t, answer, contracts.SearchDegradedMeaningTimeout, w.issue)
		overriddenStatementBound(t, w.trace.recorded()[mark:], store.StatementTimeoutSetting(time.Hour), meaningPID)
	})
	t.Run("the control: no hedge, the fallback after the bound gives it 1 s", func(t *testing.T) {
		w := newHedgeWorld(t, 0)
		endSearchStatementsAt(t, w.served, bound)
		releaseMeaning := holdMeaningStatements(t, w.database)
		releaseKeyword := holdKeywordStatements(t, w.database)
		mark := len(w.trace.recorded())
		answered := w.search(context.Background())
		_, answer := statementWaitsOrSearchAnswers(t, w.database, w.trace, mark, keyword, answered)
		answer = holdWaitingKeywordStatement(t, answer, answered, keywordStatementHeldPastTheFallback, releaseKeyword, "the search to answer")
		releaseMeaning()
		requireSearchTimedOut(t, answer, bound, w.issue)
	})
}

// A search on a server that sets no hedge (Deps.SearchHedgeAfter zero, DISPATCH_SEARCH_HEDGE_AFTER
// unset, as every deployment that has not set it) runs its meaning statement alone under its whole
// bound, and then, where the bound ended it, the fallback after the bound.
//
// A meaning statement its bound ends is followed by one keyword statement, which starts only once
// the meaning statement has ended, under the 1 s of the fallback after the bound
// (searchTimeoutFallbackBudget), and whose hits are answered marked meaning_timeout.
//
// A meaning answer that is slow runs no second statement: the search's meaning answer is held
// (statementTrace.holdRollbackAfter), and the same search on a hedged server, started after it with
// its answer held the same way, is waited on until its hedge starts its keyword statement
// (statementTrace.holdStart). The search with no hedge has then waited for its meaning answer longer
// than the hedged one had when its hedge started, and has started no keyword statement; let go, it
// answers in full, having run the meaning statement alone.
func TestASearchWithNoHedgeFallsBackAfterTheBound(t *testing.T) {
	t.Parallel()
	meaning, keyword := hedgeStatements()
	t.Run("a meaning statement its bound ends", func(t *testing.T) {
		w := newHedgeWorld(t, 0)
		endSearchStatementsAt(t, w.served, time.Hour)
		w.served.searchFallbackBudget = pastTheRun
		w.trace.boundStart(meaning, 2*time.Second)
		release := holdMeaningStatements(t, w.database)
		mark := len(w.trace.recorded())
		answer := searchBeforeTheBinaryDeadline(t, w.handler, aliceSearch(t.Context(), "/api/v1/search", "q="+hedgeQuery))
		release()
		requireSearchAnswered(t, answer, contracts.SearchDegradedMeaningTimeout, w.issue)
		events := w.trace.recorded()[mark:]
		meaningEnded, keywordStarted := statementTraceAt(events, meaning, true), statementTraceAt(events, keyword, false)
		if meaningEnded < 0 || keywordStarted < meaningEnded {
			t.Fatalf("the meaning statement ended at %d of the search's statements and the keyword statement started at %d, "+
				"want the keyword statement started only after the meaning statement ended: %+v", meaningEnded, keywordStarted, events)
		}
	})
	t.Run("a slow meaning answer", func(t *testing.T) {
		still, hedged := newHedgeWorld(t, 0), newHedgeWorld(t, 100*time.Millisecond)
		endSearchStatementsAt(t, still.served, time.Hour)
		endSearchStatementsAt(t, hedged.served, time.Hour)
		stillAnswer := still.trace.holdRollbackAfter(t, meaning)
		mark := len(still.trace.recorded())
		stillAnswered := still.search(t.Context())
		testwait.Receive(t, "the meaning answer of the search with no hedge to be held", stillAnswer.reached())
		hedgedAnswer := hedged.trace.holdRollbackAfter(t, meaning)
		hedgedStart := hedged.trace.holdStart(t, keyword)
		hedgedAnswered := hedged.search(t.Context())
		testwait.Receive(t, "the hedged search's hedge to start its keyword statement", hedgedStart.reached())
		if started := statementTraceAt(still.trace.recorded()[mark:], keyword, false); started >= 0 {
			t.Errorf("the search with no hedge started its keyword statement while its meaning answer was held")
		}
		hedgedAnswer.release()
		hedgedStart.release()
		requireSearchAnswered(t, testwait.Receive(t, "the hedged search to answer", hedgedAnswered), "", hedged.issue)
		stillAnswer.release()
		requireSearchAnswered(t, testwait.Receive(t, "the search with no hedge to answer", stillAnswered), "", still.issue)
		requireMeaningStatementAlone(t, still.trace.recorded()[mark:], "the search with no hedge")
	})
}

func requireMeaningStatementAlone(t *testing.T, events []statementTraceEvent, who string) {
	t.Helper()
	meaning, keyword := hedgeStatements()
	ran := map[string]int{}
	for _, event := range events {
		if !event.ended && (event.sql == meaning || event.sql == keyword) {
			ran[event.sql]++
		}
	}
	if want := map[string]int{meaning: 1}; !maps.Equal(ran, want) {
		t.Errorf("%s ran its meaning statement %d times and its keyword statement %d times, want the meaning statement once alone",
			who, ran[meaning], ran[keyword])
	}
}

// A hedged search whose meaning statement answers before the hedge runs no second statement: on a
// server whose hedge starts a second before the bound, a search answers in full having run its
// meaning statement once and no keyword statement.
func TestAHedgedSearchWhoseMeaningStatementAnswersFirstRunsNoSecondStatement(t *testing.T) {
	t.Parallel()
	w := newHedgeWorld(t, SearchStatementBound-time.Second)
	mark := len(w.trace.recorded())
	answer := searchBeforeTheBinaryDeadline(t, w.handler, aliceSearch(t.Context(), "/api/v1/search", "q="+hedgeQuery))
	requireSearchAnswered(t, answer, "", w.issue)
	requireMeaningStatementAlone(t, w.trace.recorded()[mark:], "the search")
}

// A search at a cut keeps its split of the bound (searchBoundsAtACut) on a server that sets the
// hedge, however soon the hedge would start: its meaning statement runs under its share and, once
// that share has ended it, its keyword statement at the cut runs after it, under the keyword share,
// and answers its hits marked meaning_timeout. The hedge is 1 ms and the meaning share 100 ms, so a
// search at a cut that hedged would start its keyword statement while its meaning statement still
// ran, which the order of the statements read here fails.
func TestASearchAtACutKeepsItsSplitOnAServerThatHedges(t *testing.T) {
	t.Parallel()
	trace := &statementTrace{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: trace, searchHedgeAfter: time.Millisecond},
		"CUTHEDGE", "Tend the herb garden", "The gardener's notes.")
	comment := w.comment(t, "The marigold bed needs water.")
	cut := w.cut(t)
	w.fill(t, cut)
	versions := store.TextVersions{Cut: cut.Time()}
	keywordAtTheCut, err := asof.Bind(searchAsOfQuery(versions, true, searchKinds(0)), cut)
	if err != nil {
		t.Fatalf("bind the keyword statement to the cut: %v", err)
	}
	meaningAtTheCut, err := asof.Bind(searchAsOfMeaningQuery(versions, true, searchKinds(0)), cut)
	if err != nil {
		t.Fatalf("bind the meaning statement to the cut: %v", err)
	}
	const meaningShare = 100 * time.Millisecond
	splitSearchStatementsAtACut(t, w.served, meaningShare, searchKeywordBudgetAtACut)
	release := holdMeaningStatements(t, w.database)
	mark := len(trace.recorded())
	query := url.Values{"q": {"marigold"}, asOfParameter: {cut.String()}}.Encode()
	answered := searchBeforeTheBinaryDeadline(t, w.handler, aliceSearch(t.Context(), "/api/v1/search/results", query))
	release()
	if answered.Code != http.StatusOK || answered.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("the search at the cut answered %d %s=%q %s, want 200 at the cut %s", answered.Code,
			contracts.DispatchAsOfHeader, answered.Header().Get(contracts.DispatchAsOfHeader), answered.Body.String(), cut)
	}
	at := searchAnswer{SearchResponse: decodeBody[displaymodel.SearchResponse](t, answered)}
	if at.Degraded != contracts.SearchDegradedMeaningTimeout || at.hit("comment", comment) == nil {
		t.Fatalf("the search at the cut answered %+v (degraded %q), want the comment %s marked %q",
			at.Results, at.Degraded, comment, contracts.SearchDegradedMeaningTimeout)
	}
	events := trace.recorded()[mark:]
	meaningEnded, keywordStarted := statementTraceAt(events, meaningAtTheCut, true), statementTraceAt(events, keywordAtTheCut, false)
	if meaningEnded < 0 || keywordStarted < meaningEnded {
		t.Fatalf("the meaning statement at the cut ended at %d of the search's statements and the keyword statement at the cut "+
			"started at %d, want the keyword statement started only after the meaning statement ended", meaningEnded, keywordStarted)
	}
}

type observedSearchBound struct {
	statement string
	bound     time.Duration
	err       error
}

type observedSearchBounds struct {
	*statementTrace
	targets map[string]string
	mu      sync.Mutex
	seen    []observedSearchBound
}

func (b *observedSearchBounds) observe(statement, name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.targets[statement] = name
}

func (b *observedSearchBounds) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = b.statementTrace.TraceQueryStart(ctx, conn, data)
	b.mu.Lock()
	name, observed := b.targets[data.SQL]
	b.mu.Unlock()
	if observed {
		var seconds float64
		err := conn.QueryRow(ctx, `select extract(epoch from current_setting('statement_timeout')::interval)::float8`).Scan(&seconds)
		b.mu.Lock()
		b.seen = append(b.seen, observedSearchBound{statement: name, bound: time.Duration(seconds * float64(time.Second)), err: err})
		b.mu.Unlock()
	}
	return ctx
}

func (b *observedSearchBounds) require(t *testing.T, wants map[string]time.Duration) {
	t.Helper()
	b.mu.Lock()
	seen := slices.Clone(b.seen)
	b.mu.Unlock()
	counts := map[string]int{}
	for _, read := range seen {
		counts[read.statement]++
		want, expected := wants[read.statement]
		if !expected || read.err != nil || read.bound != want {
			t.Errorf("%s ran with PostgreSQL statement_timeout %s (%v), want %s",
				read.statement, read.bound, read.err, want)
		}
	}
	for statement := range wants {
		if counts[statement] != 1 {
			t.Errorf("%s ran %d times, want once", statement, counts[statement])
		}
	}
}
