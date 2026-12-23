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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/longtx"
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

// endSearchStatementsAt points served's bound on a search statement (server.searchBound, which
// statementBound reads) at `at` until t ends. beginSearchScan sets the bound from it on
// every search transaction of that server, so a keyword or meaning statement is then ended by the
// server rather than answered, without a test waiting production's 4.5 s out, and the
// 503 the search route answers names the bound of the statement that ran out, as its
// statement_timeout held it: `at`, or for a meaning statement at a cut its share of `at`
// (searchBoundsAtACut).
//
// The bound is a field of the one server the test built, so the test runs beside the others: no
// server of another test reads it, and every one of them keeps production's bound
// (TestMeaningScanAppliesTheServersBoundToItsTransaction,
// TestKeywordScanAppliesTheBoundAndTheConnectionCheckToItsTransaction,
// TestSearchScansAtACutApplyTheBoundAndTheConnectionCheck,
// TestEverySearchStatementRunsInsideItsBoundedTransaction and
// TestEverySearchStatementAtACutRunsInsideItsBoundedTransaction among them). The scan lists
// stay package variables, so a test that replaces one (TestMeaningScanRollsBackWhenASettingFails,
// which changes searchMeaningScan) calls no t.Parallel. The field is written before the request it
// bounds and put back once t ends, on the test's own goroutine, so a request served between the
// two reads the shortened bound and one served after reads the bound before it.
//
// The shortened bound alone does not end a statement. On a test database of a few rows a meaning
// statement itself executes in well under a millisecond (0.14 to 0.53 ms measured on Postgres
// 18); what takes longer is its plan, 9 to 18 ms for each custom plan the server makes. A
// backend that reuses a plan it has already made answers the statement inside the bound: 39
// runs of 40 did with plan_cache_mode = force_generic_plan, and one run of the whole package saw
// a search answered in 7 ms. So each test below also holds a table the statement reads
// (holdMeaningStatements, holdKeywordStatements): the statement waits however fast it would
// run, and the bound is what ends it. Were the bound ever to end one of the `set local`
// statements it precedes instead, beginSearchScan would fail with that same cancellation, and
// each caller below reports it the same way. A search of the present also runs its bm25 read
// (readBM25) under the same bound, and no hold holds that read; a bound that ends the read falls
// back the same way. So no test here depends on which statement the bound ends, except the two
// rows that read in the trace that the bound ended the meaning statement
// (TestAHedgedSearchWhoseMeaningStatementRunsOutAnswersItsKeywordHitsWithinItsBound and
// TestASearchWithNoHedgeFallsBackAfterTheBound): they set the bound to 2 s, which the read fits in.
func endSearchStatementsAt(t *testing.T, served *server, at time.Duration) {
	t.Helper()
	bound := served.searchBound
	served.searchBound = at
	testcleanup.Add(t, func() { served.searchBound = bound })
}

// splitSearchStatementsAtACut points served's bound on a search statement at meaning+keyword and
// its budget at a cut (server.searchCutKeywordBudget) at keyword until t ends, so a search at a cut
// on served runs its meaning statement under meaning and the keyword statement its meaning timeout
// falls back to under keyword (searchBoundsAtACut).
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
func TestSearchBoundsPreservePerServerAndCutOverrides(t *testing.T) {
	t.Parallel()
	cut, err := asof.ParseCut("2026-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	present := context.Background()
	atCut := asof.WithCut(present, cut)
	const budget = searchKeywordBudgetAtACut
	for _, row := range []struct {
		name                            string
		regular, cut, keyword, fallback time.Duration
		wantRegular, wantFallback       time.Duration
		wantCutMeaning, wantCutKeyword  time.Duration
	}{
		{name: "production zero values",
			wantRegular: SearchStatementBound, wantFallback: time.Second,
			wantCutMeaning: searchCutBound - budget, wantCutKeyword: budget},
		{name: "regular bound also supplies an unset cut bound", regular: 20 * time.Second,
			wantRegular: 20 * time.Second, wantFallback: time.Second,
			wantCutMeaning: 20*time.Second - budget, wantCutKeyword: budget},
		{name: "keyword override leaves the present alone", keyword: 2 * time.Second,
			wantRegular: SearchStatementBound, wantFallback: time.Second,
			wantCutMeaning: searchCutBound - 2*time.Second, wantCutKeyword: 2 * time.Second},
		{name: "present fallback override leaves the cut alone", fallback: 3 * time.Second,
			wantRegular: SearchStatementBound, wantFallback: 3 * time.Second,
			wantCutMeaning: searchCutBound - budget, wantCutKeyword: budget},
		{name: "routed cut bound leaves the present alone", cut: 66 * time.Second,
			wantRegular: SearchStatementBound, wantFallback: time.Second,
			wantCutMeaning: 66*time.Second - budget, wantCutKeyword: budget},
		{name: "cut bound takes precedence over the regular bound", regular: 20 * time.Second, cut: 66 * time.Second,
			wantRegular: 20 * time.Second, wantFallback: time.Second,
			wantCutMeaning: 66*time.Second - budget, wantCutKeyword: budget},
		{name: "whole bounds and budgets all overridden",
			regular: 20 * time.Second, cut: 66 * time.Second, keyword: 4 * time.Second, fallback: 3 * time.Second,
			wantRegular: 20 * time.Second, wantFallback: 3 * time.Second,
			wantCutMeaning: 62 * time.Second, wantCutKeyword: 4 * time.Second},
		{name: "degraded page control", cut: budget + 100*time.Millisecond,
			wantRegular: SearchStatementBound, wantFallback: time.Second,
			wantCutMeaning: 100 * time.Millisecond, wantCutKeyword: budget},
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
			if meaning, fallback := other.searchBounds(present); meaning != SearchStatementBound || fallback != time.Second {
				t.Errorf("another server's present bounds = (%s, %s), want (%s, 1s)", meaning, fallback, SearchStatementBound)
			}
			if meaning, keyword := other.searchBounds(atCut); meaning != searchCutBound-budget || keyword != budget {
				t.Errorf("another server's cut bounds = (%s, %s), want (%s, %s)", meaning, keyword, searchCutBound-budget, budget)
			}
		})
	}
}

// holdMeaningStatements locks embeddings, the table every meaning statement reads its vectors
// from, in ACCESS EXCLUSIVE mode on a transaction of the test's own, and answers the function
// that rolls that transaction back; the test's cleanup rolls it back too, should the test end
// first. A meaning statement started while the lock is held waits for it, and Postgres checks a
// statement's statement_timeout while the statement waits for a lock as it does while the
// statement runs, so until the release such a statement can be ended by the server's bound on
// it and never answered. That is what lets these tests assert what a caller makes of a
// statement the server ended without betting that the bound is shorter than the statement
// (endSearchStatementsAt says why that bet loses).
//
// Nothing else on these tests' paths reads embeddings: search's own key and numnode reads, the
// related-item check's keyword stage and the fill's progress read (embeddingProjectKeysFilled)
// read other tables, so only the meaning statement waits. The lock is taken after the test has
// written its embeddings (processAllPending) and released before the server's cleanups, so
// neither those writes nor the server's own shutdown queue behind it.
func holdMeaningStatements(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	return holdLock(t, database, "lock table embeddings in access exclusive mode")
}

// holdKeywordStatements is holdMeaningStatements for the keyword statement: it locks
// message_blocks, which the statement's read of its page's texts names for every set of kinds
// (searchPageAndTailReading's text of a message's block), whether or not the set asks for
// messages, at the present and at a cut alike, and Postgres locks every table a statement names
// before it plans or runs it. Nothing else on a keyword search's path reads message_blocks:
// search's own key and numnode reads read issues or nothing, the drain before a search of the
// present reads the items' own rows, not their blocks, the bm25 read reads search_items and the
// posts' own rows, and attachAskStates runs only once the statement has answered. The hold is not
// on messages, which the keyword statement names as well, since the bm25 read, which a search of
// the present runs before its keyword statement and before its meaning statement alike
// (readBM25), names messages too, to leave out the posts a delete has marked
// (searchBM25OwnerFilter): a hold on messages holds that read, and a hedged search would wait on
// its read, not on its keyword statement. The meaning statement's page read names message_blocks
// too, so the hold holds that statement as well, which no test that takes it depends on being
// otherwise: each lets the meaning statement end first, holds it on embeddings as well, or ends
// the search before either statement answers.
func holdKeywordStatements(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	return holdLock(t, database, "lock table message_blocks in access exclusive mode")
}

// A meaning search of the present needs the BM25 plan settings before its first read, which
// beginMeaningRead gives it; a meaning search at a cut and a related-item check
// (beginMeaningScan) must keep the connection's setting.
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
		begin func(read searchRead) error
		want  string
	}{
		{"related-item check", func(read searchRead) error { return served.beginMeaningScan(ctx, read) }, "on"},
		{"meaning search at a cut", func(read searchRead) error {
			return served.beginMeaningRead(asof.WithCut(ctx, cut), atCut, searchStatementBound, read)
		}, "on"},
		{"meaning search of the present", func(read searchRead) error {
			return served.beginMeaningRead(ctx, searchParameters{text: "orrery", limit: searchDefaultLimit, viewer: everyProjectViewer}, searchStatementBound, read)
		}, "off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			if err := tc.begin(func(ctx context.Context, tx pgx.Tx, _ time.Time) error {
				return tx.QueryRow(ctx, "show enable_seqscan").Scan(&got)
			}); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("enable_seqscan = %q, want %q", got, tc.want)
			}
		})
	}
}

// A meaning query's transaction carries the server's own bounds, read from the transaction itself
// rather than from the list that set them: a search whose caller has gone cannot be cancelled
// while the pool is full, since pgx cancels out of band and a CancelRequest needs a connection of
// its own, so the statement has to end itself, at SearchStatementBound; and the transaction ends
// within the 5 s the server keeps each of its transactions to, its transaction_timeout past the
// statements' bound (searchTransactionMargin), so Postgres ends a statement first and the search
// answers 503 SEARCH_TIMEOUT on a connection that stays whole. The connection check is read beside
// them, the other half of that: a backend whose client closed its connection ends its statement
// within a second. The two index settings are read with them: all of them reach a query the same
// way, and a list that lost one of them fails here. It holds for the transaction a meaning search
// opens (beginMeaningRead, under the bound searchBounds gives it, as runMeaningSearch does), whose
// statements up to its bm25 read run under the keyword half's bound (searchReadScan) and whose
// walks run at their own ef_search (searchMeaningWalkScan), and for a related-item check's
// (beginMeaningScan).
//
// The settings are local to the transaction, so the connection goes back to the pool without them.
func TestMeaningScanAppliesTheServersBoundToItsTransaction(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	served := directServer(deps)
	for _, scan := range []struct {
		name      string
		begin     func(read searchRead) error
		statement time.Duration
		efSearch  string
	}{
		{"meaning search", func(read searchRead) error {
			bound, _ := served.searchBounds(ctx)
			return served.beginMeaningRead(ctx, searchParameters{text: "orrery", project: "ORRERY", limit: searchDefaultLimit, viewer: everyProjectViewer}, bound, read)
		}, searchKeywordBound, strconv.Itoa(searchMeaningWalkSearch)},
		{"related-item check", func(read searchRead) error { return served.beginMeaningScan(ctx, read) }, SearchStatementBound, "400"},
	} {
		t.Run(scan.name, func(t *testing.T) {
			var statementMS, transactionMS float64
			var check, efSearch, iterativeScan string
			if err := scan.begin(func(ctx context.Context, tx pgx.Tx, _ time.Time) error {
				return tx.QueryRow(ctx, `select extract(epoch from current_setting('statement_timeout')::interval) * 1000,
					extract(epoch from current_setting('transaction_timeout')::interval) * 1000,
					current_setting('client_connection_check_interval'), current_setting('hnsw.ef_search'), current_setting('hnsw.iterative_scan')`).
					Scan(&statementMS, &transactionMS, &check, &efSearch, &iterativeScan)
			}); err != nil {
				t.Fatalf("read the settings the meaning transaction applies: %v", err)
			}
			if statementMS != float64(scan.statement.Milliseconds()) {
				t.Fatalf("statement_timeout = %g ms in a meaning query's transaction, want %d: the server's own bound is what "+
					"ends a search whose caller has gone, since pgx cannot deliver a cancellation when the pool is full", statementMS, scan.statement.Milliseconds())
			}
			if transactionMS <= statementMS || transactionMS >= 5000 {
				t.Fatalf("transaction_timeout = %g ms in a meaning query's transaction, want past its statements' %g ms and under "+
					"the 5,000 ms within which the server ends each of its transactions", transactionMS, statementMS)
			}
			if check != "1s" {
				t.Fatalf("client_connection_check_interval = %q in a meaning query's transaction, want 1s: the check is what "+
					"ends a statement whose client closed its connection before the bound does", check)
			}
			if efSearch != scan.efSearch || iterativeScan != "relaxed_order" {
				t.Fatalf("hnsw.ef_search = %q and hnsw.iterative_scan = %q, want %s and relaxed_order", efSearch, iterativeScan, scan.efSearch)
			}

			var pooledStatementMS, pooledTransactionMS float64
			var pooledCheck string
			if err := database.Pool.QueryRow(ctx, `select extract(epoch from current_setting('statement_timeout')::interval) * 1000,
				extract(epoch from current_setting('transaction_timeout')::interval) * 1000,
				current_setting('client_connection_check_interval')`).Scan(&pooledStatementMS, &pooledTransactionMS, &pooledCheck); err != nil {
				t.Fatalf("read the bounds and client_connection_check_interval outside a meaning transaction: %v", err)
			}
			if pooledStatementMS == statementMS || pooledTransactionMS == transactionMS || pooledCheck == "1s" {
				t.Fatalf("statement_timeout = %g ms, transaction_timeout = %g ms and client_connection_check_interval = %q outside the "+
					"meaning transaction, want the server's own defaults: `set local` must not follow a pooled connection to the next request",
					pooledStatementMS, pooledTransactionMS, pooledCheck)
			}
		})
	}
}

// The keyword statement's transaction, opened as a search of the present opens it under
// production's statement bound, carries the keyword half's bound (searchKeywordBound), which holds
// it up to the bm25 read, and the same connection check as a meaning query's, read with `show`
// inside the transaction a keyword search opens (beginKeywordRead); and the server's own defaults
// outside it before and after: both are local to the transaction, so the connection goes back to
// the pool without them.
func TestKeywordScanAppliesTheBoundAndTheConnectionCheckToItsTransaction(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	defaultTimeout, defaultCheck := showSearchScanSettings(t, database.Pool, "before the keyword scan")
	keywordTimeout := shownStatementTimeout(t, database.Pool, searchKeywordBound)
	if defaultTimeout == keywordTimeout || defaultCheck == "1s" {
		t.Fatalf("statement_timeout = %q and client_connection_check_interval = %q on the pool before any scan, "+
			"want defaults other than the scan's, or this test reads nothing", defaultTimeout, defaultCheck)
	}

	if err := directServer(deps).beginKeywordRead(ctx, searchParameters{text: "orrery", limit: searchDefaultLimit, viewer: everyProjectViewer}, searchStatementBound, func(ctx context.Context, tx pgx.Tx, _ time.Time) error {
		if timeout, check := showSearchScanSettings(t, tx, "inside the keyword scan"); timeout != keywordTimeout || check != "1s" {
			t.Fatalf("statement_timeout = %q and client_connection_check_interval = %q in the keyword statement's "+
				"transaction, want %s and 1s", timeout, check, keywordTimeout)
		}
		return nil
	}); err != nil {
		t.Fatalf("run the keyword scan: %v", err)
	}
	if timeout, check := showSearchScanSettings(t, database.Pool, "after the keyword scan"); timeout != defaultTimeout || check != defaultCheck {
		t.Fatalf("statement_timeout = %q and client_connection_check_interval = %q outside the keyword transaction, "+
			"want the defaults %q and %q: `set local` must not follow a pooled connection to the next request",
			timeout, check, defaultTimeout, defaultCheck)
	}
}

// shownStatementTimeout is statement_timeout as `show` prints it once bound is set, in a
// transaction of pool's that it rolls back.
func shownStatementTimeout(t *testing.T, pool *store.Pool, bound time.Duration) string {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that shows the %s bound: %v", bound, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(bound)); err != nil {
		t.Fatalf("set the %s bound: %v", bound, err)
	}
	shown, _ := showSearchScanSettings(t, tx, "under the "+bound.String()+" bound")
	return shown
}

// showSearchScanSettings reads statement_timeout and client_connection_check_interval with
// `show` on q, where says where for a failure.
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
// transaction it opened back rather than running its read in a half-set one or leaving the
// connection it was opened on acquired for good. The settings are one Exec now, so a refused
// entry fails the statement the sound ones were sent in, and the rollback is the only thing
// that returns the connection: the pool's count of acquired connections is what reads it.
//
// The refused entry is a bad duration for statement_timeout, a parameter Postgres itself
// defines: hnsw.ef_search is pgvector's, and a server that has not loaded the module reads it
// as a placeholder and takes any text for it.
//
// It reads the error's text too. The Go side no longer names which setting failed, since there
// is one Exec to name; Postgres's own message still does, and that is what the server logs.
//
//nolint:paralleltest // it writes the package variable searchMeaningScan.
func TestMeaningScanRollsBackWhenASettingFails(t *testing.T) {
	_, database, deps := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	healthy := searchMeaningScan
	searchMeaningScan = []string{`set local statement_timeout = 'not a duration'`}
	testcleanup.Add(t, func() { searchMeaningScan = healthy })

	before := database.Pool.Stat().AcquiredConns()
	read := false
	err := directServer(deps).beginMeaningScan(ctx, func(context.Context, pgx.Tx, time.Time) error {
		read = true
		return nil
	})
	if err == nil || read {
		t.Fatalf("the meaning scan over a setting the server refuses answered %v and ran its read: %t, want the failure reported and no read", err, read)
	}
	if got := database.Pool.Stat().AcquiredConns(); got != before {
		t.Fatalf("the pool holds %d acquired connections after a failed meaning scan, want %d: the transaction a "+
			"setting failed on is rolled back here, never left holding its connection", got, before)
	}
	if !strings.Contains(err.Error(), "statement_timeout") {
		t.Fatalf("a refused setting answered %v, want Postgres's own message naming statement_timeout: the Go side "+
			"no longer names which setting failed", err)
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
			// The query shares no word with the issue, so the hit below came from the meaning
			// query alone: this server answered the same search before the bound was shortened,
			// and what the 503 after it reports is the statement the server ended, not a broken
			// fixture.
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

// A meaning statement timeout returns marked keyword hits when the keyword read succeeds.
//
//nolint:paralleltest // it swaps the process-wide logger (captureLog, logtest.SetDefault).
func TestSearchReturnsMarkedKeywordHitsAfterMeaningTimeout(t *testing.T) {
	const title, query = "Celestial navigation device maintenance", "navigation"
	embedder := &fakeEmbedder{vectors: map[string][]float32{query: queryVector()}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "BOUND", title, "Routine upkeep notes.")
	logged := captureLog(t)
	endSearchStatementsAt(t, served, 100*time.Millisecond)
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
	if !store.TextNamesSQLState(logged.String(), pgerrcode.QueryCanceled) {
		t.Fatalf("search did not log the original PostgreSQL timeout: %s", logged.String())
	}
}

// A meaning walk whose transaction has passed its first call's gate (searchMeaningWalkCalls) ends
// the meaning statement as its bound does, and the search answers its keyword hits, marked. Past
// the gate of the call that would resume it, and short of its first call's, the walk makes no call
// after its first (requireIssueWalkEndsAtItsResumeGate). A search's issue walk sets that gate soon
// before its first call's, sooner than a search held on embeddings reaches its walk once the hold
// ends, so the walk is read on its own, in a transaction of the search's settings. Each
// transaction records its deadline (searchDeadlineSetting), so each gate is measured from it
// (searchWalkDeadline).
func TestASearchWhoseMeaningWalkPassedAGateReturnsMarkedKeywordHits(t *testing.T) {
	// Not parallel: it swaps the process-wide logger (captureLog, logtest.SetDefault).
	first := walkGate(searchStatementBound, searchMeaningWalkCalls["meaning_issue"].present.first)
	if first >= searchStatementBound.Milliseconds() {
		t.Fatalf("the issue walk's first call's gate (%d ms) is not before the meaning statement's bound (%s)", first, searchStatementBound)
	}
	t.Run("first call", func(t *testing.T) {
		requireMarkedSearchPastAWalkGate(t, "first call", first)
	})
	t.Run("resume", func(t *testing.T) {
		requireIssueWalkEndsAtItsResumeGate(t, newRelatedGateFixture(t), searchMeaningWalkOfThePresent, searchMeaningWalkScan...)
	})
}

// A meaning walk is gated at the deadline its transaction records (dispatch.search_deadline,
// searchWalkDeadline), before its transaction_timeout and the server's 5 s, whatever that deadline
// is: past its first call's gate the index hands up no row, and a search whose meaning transaction
// records it answers its keyword hits, marked, rather than failing. Both transactions record, after
// the deadline searchScanSettings records, one a second short of the statements' bound, which the
// search's statements then run to as well (searchStatementLeft).
func TestAMeaningWalkWhoseTransactionRecordsItsDeadlineIsGatedAtIt(t *testing.T) {
	// Not parallel: it swaps the process-wide logger (captureLog, logtest.SetDefault) and writes the
	// package variable searchMeaningScan.
	const end = searchStatementBound - time.Second
	record := searchDeadlineSetting(end)
	calls := searchMeaningWalkCalls["meaning_issue"]
	first, searchFirst := walkGate(end, calls.check.first), walkGate(end, calls.present.first)
	fixture := newRelatedGateFixture(t)
	ctx := context.Background()

	tx := beginRelatedWalkRead(t, ctx, fixture.database, record)
	awaitTransactionAge(t, ctx, tx, first)
	returned, walked := runRelatedIssueWalk(t, ctx, tx, relatedIssueWalk(searchMeaningWalkOfTheCheck), fixture.plain)
	if returned != 0 {
		t.Fatalf("the issue walk of a transaction whose deadline is %s past its start handed up %d rows past its first call's gate at %d ms; want none",
			end, returned, first)
	}
	requireGateEnded(t, "the issue walk of a transaction that records its deadline", walked, first)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("end the walk's transaction: %v", err)
	}

	healthy := searchMeaningScan
	searchMeaningScan = append(slices.Clip(healthy), record)
	testcleanup.Add(t, func() { searchMeaningScan = healthy })
	requireMarkedSearchPastAWalkGate(t, "first call", searchFirst)
}

// A walk's call that its gate lets start at the latest moment ends before the deadline its
// transaction records, though it takes as long as the longest such call measured cold, grown to
// production's size, and the gate lets no call start later. For each reader, a transaction opened
// on the reader's settings records its deadline as the reader's meaning transaction does
// (searchScanSettings), waits on Postgres's clock past every gate the reader's walks name, and calls
// each gate as its walk calls it (searchMeaningCandidates): each refuses its call and names the
// moment it refuses from, and that moment plus the call's measured wall times its growth to 2.4
// times the recipe fixture's index (searchMeaningWalkCalls says how each was measured) is before
// the deadline. The figures are the measurement's, so a bound sized short of a call's grown wall
// lets that call start where it would run past the deadline.
func TestAWalkCallStartedAtItsGateEndsBeforeTheDeadlineItsTransactionRecords(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	type measured struct {
		walk, call     string
		wallMS, growth float64
	}
	for _, reader := range []struct {
		name     string
		walk     searchMeaningWalk
		settings []string
		calls    []measured
	}{
		{"the related-item check", searchMeaningWalkOfTheCheck, nil, []measured{
			{"meaning_issue", "first", 1114, 1}, {"meaning_issue", "resumed", 1513, 1.461},
			{"meaning_ask", "first", 1430, 1}, {"meaning_ask", "resumed", 1230, 1.481},
			{"meaning_message", "first", 980, 2.193}, {"meaning_message", "resumed", 1904, 1.400},
		}},
		{"a search of the present", searchMeaningWalkOfThePresent, searchMeaningWalkScan, []measured{
			{"meaning_issue", "first", 363, 1.951}, {"meaning_issue", "resumed", 588, 1.446},
			{"meaning_ask", "first", 292, 1.817}, {"meaning_ask", "resumed", 715, 1.056},
			{"meaning_message", "first", 964, 1.882}, {"meaning_message", "resumed", 352, 1},
		}},
	} {
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			left := func(call measured) int64 {
				calls := searchMeaningWalkCalls[call.walk].of(reader.walk)
				if call.call == "resumed" {
					return searchWalkLeft(calls.resumed).Milliseconds()
				}
				return searchWalkLeft(calls.first).Milliseconds()
			}
			tx := beginRelatedWalkRead(t, ctx, database, reader.settings...)
			var deadline int64
			if err := tx.QueryRow(ctx, `select round(extract(epoch from `+searchWalkDeadline+` - transaction_timestamp()) * 1000)::bigint`).Scan(&deadline); err != nil {
				t.Fatalf("read the deadline the walks' transaction records: %v", err)
			}
			if deadline != searchStatementBound.Milliseconds() {
				t.Fatalf("the walks' transaction records its deadline %d ms past its start; want the statements' bound, %s", deadline, searchStatementBound)
			}
			var latest int64
			for _, call := range reader.calls {
				latest = max(latest, deadline-left(call))
			}
			awaitTransactionAge(t, ctx, tx, latest)
			for _, call := range reader.calls {
				what := call.walk + "'s " + call.call + " call"
				gate := walkGateRefusal(t, ctx, tx, what, call.walk, left(call))
				grown := call.wallMS * call.growth
				end := float64(gate) + grown
				t.Logf("%s may start until %d ms into its transaction; measured %.0f ms cold, x %.3f = %.0f ms at 2.4x, it ends at %.0f ms, the deadline at %d ms",
					what, gate, call.wallMS, call.growth, grown, end, deadline)
				if end >= float64(deadline) {
					t.Errorf("%s, started at %d ms, the latest its gate lets it start, ends at %.0f ms (%.0f ms measured cold x %.3f growth), not before its transaction's deadline at %d ms",
						what, gate, end, call.wallMS, call.growth, deadline)
				}
			}
		})
	}
}

// walkGateRefusal calls the gate of a walk's call on tx as the walk calls it
// (searchMeaningCandidates), left the milliseconds the call needs, in a savepoint rolled back after
// it, and answers how many milliseconds into its transaction the gate refuses from. It fails the
// test unless the gate refuses the call, as a statement timeout ends one.
func walkGateRefusal(t *testing.T, ctx context.Context, tx pgx.Tx, what, walk string, left int64) int64 {
	t.Helper()
	if _, err := tx.Exec(ctx, `savepoint walk_gate`); err != nil {
		t.Fatalf("open the gate's savepoint: %v", err)
	}
	var open bool
	err := tx.QueryRow(ctx, `select public.meaning_walk_within($1, `+searchWalkDeadline+`, $2)`, walk, left).Scan(&open)
	if _, rollback := tx.Exec(ctx, `rollback to savepoint walk_gate`); rollback != nil {
		t.Fatalf("roll back the gate's savepoint: %v", rollback)
	}
	_, named, found := strings.Cut(fmt.Sprint(err), "reached its gate ")
	if !searchStatementEnded(err) || !found {
		t.Fatalf("%s's gate answered %v (open %t) past the moment it names; want the call refused (SQLSTATE 57014)", what, err, open)
	}
	var gate int64
	if _, scanned := fmt.Sscanf(named, "%d ms", &gate); scanned != nil {
		t.Fatalf("%s's gate named no moment it refuses from: %v", what, err)
	}
	return gate
}

// requireMarkedSearchPastAWalkGate fails the test unless a search whose meaning statement waits on a
// hold of embeddings (holdMeaningStatements), which no statement of its transaction reads before
// it, until the transaction is ms old, past the issue walk's gate and short of the statement's own
// bound, answers its keyword hit, marked, and logs the gate at ms ending the meaning statement.
func requireMarkedSearchPastAWalkGate(t *testing.T, gate string, ms int64) {
	t.Helper()
	const title, query = "Celestial navigation device maintenance", "navigation"
	embedder := &fakeEmbedder{vectors: map[string][]float32{query: queryVector()}}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "WGATE", title, "Routine upkeep notes.")
	processAllPending(t, database, embedder)
	logged := captureLog(t)
	release := holdMeaningStatements(t, database)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, aliceSearch(t.Context(), "/api/v1/search", "q="+query))
		answered <- recorder
	}()
	testwait.UntilPolling(t, 10*time.Millisecond, "the meaning statement to wait on embeddings past the issue walk's "+gate+" gate", func() (bool, bool) {
		var past bool
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(bool_or(clock_timestamp() >= a.xact_start + $1::bigint * interval '1 millisecond'), false)
			  from pg_stat_activity a join pg_locks l on l.pid = a.pid
			 where a.datname = current_database() and l.database = (select oid from pg_database where datname = current_database())
			   and l.relation = 'embeddings'::regclass and not l.granted and a.query like '%meaning_issue_walk_gate as materialized%'`, ms).Scan(&past); err != nil {
			t.Fatalf("read the waiting meaning statement's transaction start: %v", err)
		}
		return past, past
	})
	release()
	answer := testwait.Receive(t, "the search to answer", answered)
	if answer.Code != http.StatusOK {
		t.Fatalf("search past its walk's %s gate: status=%d body=%s, want 200", gate, answer.Code, answer.Body)
	}
	var result displaymodel.SearchResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Degraded != contracts.SearchDegradedMeaningTimeout || len(result.Results) != 1 || result.Results[0].ID != issue.Key {
		t.Fatalf("search past its walk's %s gate: degraded=%q results=%+v, want %s and %s", gate, result.Degraded, result.Results,
			contracts.SearchDegradedMeaningTimeout, issue.Key)
	}
	if ended := fmt.Sprintf("reached its gate %d ms", ms); !strings.Contains(logged.String(), ended) {
		t.Fatalf("search did not log %q ending the meaning statement: %s", ended, logged.String())
	}
}

// The search route reports a keyword statement the server ended as it reports a meaning one: 503
// SEARCH_TIMEOUT, naming the bound in force, and no result. It holds on both paths that run the
// keyword statement: the bar's keystroke request (keywords_only), and a search answered by
// keywords because no embedder is configured (degraded); and on each for a search naming no kind,
// which runs searchQuery, and for one naming the issue's kind, which runs the keyword statement of
// its own set of kinds (searchKinds.statements). Each search is first answered on this server, so
// the 503 after it is the statement the server ended and not a broken fixture.
//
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

// endSearchKeywordHalfAt points served's bound on a search's keyword half (server.searchKeywordHalf,
// which keywordBound reads) at `at` until t ends, as endSearchStatementsAt does its statement
// bound, on that test's server alone.
func endSearchKeywordHalfAt(t *testing.T, served *server, at time.Duration) {
	t.Helper()
	bound := served.searchKeywordHalf
	served.searchKeywordHalf = at
	testcleanup.Add(t, func() { served.searchKeywordHalf = bound })
}

// The keyword half of a search ends at its own bound (keywordBound) while the statement bound
// stays production's (statementBound): in a search by keywords alone, whose bm25 read and
// keyword statement share it; in a search by meaning, whose bm25 read runs under it before the
// meaning statement; and in a search of documents and comments at a cut, which have no meaning arm
// there, so the search runs its keyword statement alone (wordsAloneAtACut). Each search is first
// answered on this server. Then the table its keyword read reads is held (search_items, which
// every bm25 read reads, or search_text_versions, which a keyword statement at a cut reads), the
// keyword half's bound is 200 ms, and the search answers 503 SEARCH_TIMEOUT naming those 200 ms
// within the statement bound. A search whose read ran under the statement bound would wait on the
// hold for that bound and name it.
func TestTheKeywordHalfOfASearchEndsAtItsOwnBound(t *testing.T) {
	t.Parallel()
	const title, spec = "Quillmotor gearbox maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		"quillmotor":                    queryVector(),
	}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "KHALF", title, spec)
	comment := searchComment(t, handler, issue.Key, "alice", "The sprocketwright oils the drive at dawn.")
	processAllPending(t, database, embedder)
	if bound := served.statementBound(); bound != SearchStatementBound {
		t.Fatalf("the statement bound is %s, want production's %s: the keyword half's bound must end the search under it", bound, SearchStatementBound)
	}
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	fillTextVersionsPast(t, database, cut)
	atTheCut := url.Values{"q": {"sprocketwright"}, "kind": {"document", "comment"}, asOfParameter: {cut.String()}}.Encode()
	for _, search := range []struct{ name, path, query, found, held string }{
		{"keywords only", "/api/v1/search/results", "q=quillmotor&keywords_only=true", issue.Key, "search_items"},
		{"by meaning", "/api/v1/search", "q=quillmotor", issue.Key, "search_items"},
		{"words alone at a cut", "/api/v1/search", atTheCut, comment, "search_text_versions"},
	} {
		t.Run(search.name, func(t *testing.T) {
			healthy := searchResponseOn(t, handler, search.path, search.query)
			if healthy.Degraded != "" || len(healthy.Results) != 1 || healthy.Results[0].ID != search.found {
				t.Fatalf("search before the keyword half's bound was shortened = %+v, want %s", healthy, search.found)
			}
			const bound = 200 * time.Millisecond
			endSearchKeywordHalfAt(t, served, bound)
			release := holdLock(t, database, "lock table "+search.held+" in access exclusive mode")
			started := time.Now()
			ended := searchBeforeTheBinaryDeadline(t, handler, aliceSearch(context.Background(), search.path, search.query))
			took := time.Since(started)
			release()
			requireSearchTimedOut(t, ended, bound, search.found)
			if took >= SearchStatementBound {
				t.Fatalf("the search answered after %s, want within the statement bound, %s, of its keyword half's %s bound", took, SearchStatementBound, bound)
			}
		})
	}
}

// searchRequestReadsMargin is what TestASearchThatCannotFinishKeepsEachTransactionWithinFiveSeconds
// allows a search beside its two transactions: the reads it makes outside them (the reader's visible
// projects, the query's reading) and each transaction's begin and rollback. Alone they took 0.13 to
// 0.22 s beside the 4.5 s meaning transaction (requests of 4,626 to 4,719 ms whose fallback found
// nothing at once), and under the parallel load of the api package's quarter 4 up to 1.16 s (a
// request of 5,664 ms).
const searchRequestReadsMargin = 1500 * time.Millisecond

// A search that cannot finish answers 503 SEARCH_TIMEOUT, on production's bounds, with each of its
// transactions ended within the 5 s the server keeps each of its transactions to, and the request
// within the design's whole bound. The server ends its meaning statement at SearchStatementBound,
// in the meaning transaction (beginMeaningRead); then the keyword fallback runs in a transaction of
// its own (runKeywordSearch, below runMeaningSearchWithFallback) under the fallback allowance
// (searchFallbackAllowance). So the request may take the statement bound, the allowance and the
// reads beside them (searchRequestReadsMargin), past 5 s, while no transaction reaches 5 s.
//
// The meaning statement waits on embeddings and the keyword statement on message_blocks, which the
// test holds (holdMeaningStatements, holdKeywordStatements), as statements that read more pages than
// their bounds have time for run past them on a cache a restart left cold, so the fallback runs to
// its allowance. Each transaction's length is its span on a server store whose transaction watch
// writes every span (store.WithTransactionSpansAfter): the meaning transaction's must be there, at
// about the statement bound, and the fallback's, and none of the search's may reach 5 s. Under a
// 15 s statement bound the meaning transaction's span does; a fallback that ignored its allowance
// runs to the keyword half's bound and the request ends past the whole bound.
func TestASearchThatCannotFinishKeepsEachTransactionWithinFiveSeconds(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault), which the server
	// store's transaction watch writes its span records to.
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		"wibbleflorp":                   queryVector(),
	}}
	raw := storetest.Open(t)
	watched, err := store.OpenServer(context.Background(), raw.Pool.Config().ConnString(), store.WithTransactionSpansAfter(time.Millisecond))
	if err != nil {
		t.Fatalf("open the server store: %v", err)
	}
	testcleanup.Add(t, watched.Pool.Close)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{store: watched, embedder: embedder})
	issue := createInteractionIssue(t, handler, "FIVE", title, spec)
	processAllPending(t, database, embedder)
	if bound := served.statementBound(); bound != SearchStatementBound {
		t.Fatalf("the statement bound is %s, want production's %s", bound, SearchStatementBound)
	}
	if healthy := searchResponse(t, handler, "q=wibbleflorp"); healthy.Degraded != "" || len(healthy.Results) != 1 || healthy.Results[0].ID != issue.Key {
		t.Fatalf("search while nothing is held = %+v, want the issue %s found by meaning", healthy, issue.Key)
	}
	logged := captureLog(t)
	releaseMeaning, releaseKeyword := holdMeaningStatements(t, raw), holdKeywordStatements(t, raw)
	started := time.Now()
	ended := searchBeforeTheBinaryDeadline(t, handler, aliceSearch(context.Background(), "/api/v1/search", "q=wibbleflorp"))
	took := time.Since(started)
	releaseMeaning()
	releaseKeyword()
	requireSearchTimedOut(t, ended, served.statementBound(), issue.Key)

	var meaning, fallback []time.Duration
	if err := longtx.Each(strings.NewReader(logged.String()), "test", func(entry longtx.Entry) {
		path := entry.Attributes[longtx.InitiatingPathKey]
		if entry.Message != longtx.SpanEndMessage || !strings.Contains(path, evidenceWithFallback) {
			return
		}
		us, err := strconv.ParseInt(entry.Attributes[longtx.LengthUSKey], 10, 64)
		if err != nil {
			t.Fatalf("a span end record's %s: %v", longtx.LengthUSKey, err)
		}
		length := time.Duration(us) * time.Microsecond
		switch {
		case strings.Contains(path, evidenceMeaningRead):
			meaning = append(meaning, length)
		case strings.Contains(path, evidenceKeywordSearch):
			fallback = append(fallback, length)
		}
		if length >= longtx.After {
			t.Errorf("a transaction of the search that could not finish was open %s, want under %s: %s", length, longtx.After, path)
		}
	}); err != nil {
		t.Fatalf("read the server store's span records: %v", err)
	}
	if !slices.ContainsFunc(meaning, func(length time.Duration) bool { return length >= served.statementBound()-500*time.Millisecond }) {
		t.Errorf("the meaning transaction's spans are %v, want one of at least %s, the statement bound it ran to less 500 ms", meaning, served.statementBound()-500*time.Millisecond)
	}
	if len(fallback) == 0 {
		t.Errorf("no span of the keyword fallback's transaction was recorded, want one")
	}
	if whole := served.statementBound() + served.searchFallbackAllowance() + searchRequestReadsMargin; took >= whole {
		t.Errorf("the search that could not finish answered after %s, want within %s: its meaning bound, its fallback allowance and %s for the reads beside them",
			took, whole, searchRequestReadsMargin)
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

// leaveKey marks the context of the one request leaveAsTheStatementEnds may end, carrying the
// function that ends it.
type leaveKey struct{}

// leaveAsTheStatementEnds is a tracer that ends a request's context (leaveKey) the moment
// Postgres answers one of that request's statements with SQLSTATE 57014: pgx calls
// TraceQueryEnd once the answer has come back and before it hands the error to the code that
// sent the statement, and for a statement of a batch TraceBatchQuery, or TraceBatchEnd where the
// batch's description ended it, before the batch hands the error on. left records that it did.
type leaveAsTheStatementEnds struct {
	left atomic.Bool
}

func (l *leaveAsTheStatementEnds) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (l *leaveAsTheStatementEnds) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	l.answered(ctx, data.Err)
}

func (l *leaveAsTheStatementEnds) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (l *leaveAsTheStatementEnds) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	l.answered(ctx, data.Err)
}

func (l *leaveAsTheStatementEnds) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	l.answered(ctx, data.Err)
}

// answered ends the request of ctx where err is a statement Postgres ended.
func (l *leaveAsTheStatementEnds) answered(ctx context.Context, err error) {
	if leave, ok := ctx.Value(leaveKey{}).(context.CancelFunc); ok && searchStatementEnded(err) {
		l.left.Store(true)
		leave()
	}
}

// aliceSearch is a search request on path with query, as alice, on ctx.
func aliceSearch(ctx context.Context, path, query string) *http.Request {
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, path+"?"+query, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	return request
}

// searchBeforeTheBinaryDeadline serves request and answers what the handler wrote, failing the
// case by name when the handler has not answered before the test binary's deadline less the
// shared wait's margin (testwait.Returns).
func searchBeforeTheBinaryDeadline(t *testing.T, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	testwait.Returns(t, "the search to answer", func() { handler.ServeHTTP(recorder, request) })
	return recorder
}

// requireSearchTimedOut fails the test unless answer is the refusal of a search whose statement
// the server ended at bound, the statement_timeout of the statement that ran out: 503
// SEARCH_TIMEOUT, a message naming bound that says the result is unknown and is not an empty
// one and asks for no retry (searchTimeoutMessage), and no result naming found.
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

	// The check searched by meaning on this server, before the bound on its statement was
	// shortened. It runs past every route, so its context is given the viewer its transactions
	// read (snapshotViewerOf), held for no credential.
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

// searchTransactionBegins and searchTransactionEnds say whether sql, one statement a traced pool
// sent, begins or ends a transaction. A rollback to a savepoint ends none.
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

// backendStatement is one statement a traced pool started and the backend process it ran on
// (conn.PgConn().PID()). storetest.StatementRecorder records the text alone, and which
// transaction a statement ran in is a fact of the backend it ran on.
type backendStatement struct {
	pid uint32
	sql string
}

// backendStatements records every statement started on the pool it traces (storetest.Traced),
// in the order they started, each with its backend: a batch's one by one, in the order pgx reads
// their results, which is the order it sent them.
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

// statements is a copy of what b has recorded so far.
func (b *backendStatements) statements() []backendStatement {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.seen)
}

// searchBoundSetting is the statement_timeout setting R1 holds the transaction of every meaning
// statement of the present to: SearchStatementBound in the whole milliseconds store.StatementTimeoutSetting
// writes. The search statement tests hand it to unboundedBecause with
// searchClientConnectionCheck, the interval at which Postgres checks, while the statement runs,
// that its client is still connected: every search statement's transaction holds both.
var searchBoundSetting = store.StatementTimeoutSetting(SearchStatementBound)

// searchKeywordBoundSetting is the statement_timeout setting R1 holds the transaction of every
// keyword statement to, of the present and at a cut: the keyword half's bound
// (searchKeywordBound).
var searchKeywordBoundSetting = store.StatementTimeoutSetting(searchKeywordBound)

// searchMeaningBoundAtACutSetting is the statement_timeout setting R1 holds the transaction of a
// meaning statement at a cut to: searchCutBound less what a search at a cut keeps for the keyword
// statement its meaning timeout falls back to (searchKeywordBudgetAtACut, searchBoundsAtACut).
var searchMeaningBoundAtACutSetting = store.StatementTimeoutSetting(searchCutBound - searchKeywordBudgetAtACut)

// searchTransactionBoundSettings are the settings that end the whole transaction of every search
// statement on a server that sets no bound of its own, of the present and at a cut, within 5 s:
// transaction_timeout set to 0, and then to 4,750 ms, searchTransactionMargin past the statements'
// 4.5 s (searchScanSettings). R1 holds each search statement's transaction to them.
var searchTransactionBoundSettings = []string{`set local transaction_timeout = 0`, `set local transaction_timeout = 4750`}

// unboundedBecause says why the statement at position at of seen did not run inside a
// transaction that, after its begin, ran setting and every one of more, and is empty when it did.
// setting is a parameter of its own so that every call names at least one: a call naming none
// would pass any statement that runs inside any transaction. A search statement's setting is its
// statement_timeout (searchBoundSetting, or searchMeaningBoundAtACutSetting for a meaning
// statement at a cut), with searchClientConnectionCheck in more. It reads the statements its own
// backend ran before it, newest first: a commit, rollback, end or abort met before any begin is a
// statement run outside any transaction, and a begin met before the settings is a transaction
// that did not apply them. A rollback to a savepoint ends no transaction. The message for a
// transaction that did not apply them names the `set local` statements it did run between its
// begin and the statement, oldest first, so that a statement holding another bound shows itself.
//
// apart is how the code under test sent the settings. With apart false they must all be in one
// `set local` statement, separated by "; ", as beginSearchScan sends its settings at the present
// in one Exec. With apart true each may be in a statement of its own between the begin and the
// statement, as beginSearchScan sends them at a cut, where the store refuses a list of
// statements. With one setting the two are the same.
func unboundedBecause(seen []backendStatement, at int, apart bool, setting string, more ...string) string {
	settings := append([]string{setting}, more...)
	pid := seen[at].pid
	missing := slices.Clone(settings)
	var ran []string // the `set local` statements met after the begin, newest first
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
			holds := func(wanted string) bool { return slices.Contains(held, wanted) }
			if apart {
				missing = slices.DeleteFunc(missing, holds)
			} else if !slices.ContainsFunc(settings, func(wanted string) bool { return !holds(wanted) }) {
				missing = nil
			}
		}
	}
	return fmt.Sprintf("it ran on backend %d, which began no transaction before it", pid)
}

// refusingQueryEmbedder is fakeEmbedder with one query it answers no embedding for, as a model
// service that did not answer: a search for that text is answered by keywords alone and stamped
// degraded, on the same server whose other searches run the meaning statements.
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

// The names of searchStatements' four fields, as a test names a set's statement
// (searchSetStatementName).
const (
	searchKeywordField       = "keyword"
	searchMeaningEveryField  = "meaningEvery"
	searchMeaningScopedField = "meaningScoped"
	searchMeaningJoinedField = "meaningJoined"
)

// searchStatementField is one of a set's four texts with the name of the field that holds it.
type searchStatementField struct{ name, text string }

// fields lists the set's SQL texts in searchStatements' field order.
func (s *searchStatements) fields() [4]searchStatementField {
	return [...]searchStatementField{
		{searchKeywordField, s.keyword},
		{searchMeaningEveryField, s.meaningEvery},
		{searchMeaningScopedField, s.meaningScoped},
		{searchMeaningJoinedField, s.meaningJoined},
	}
}

// searchSetStatementName is how a test names one of a set's four texts: `set 5 meaningScoped`.
func searchSetStatementName(set searchKinds, field string) string {
	return fmt.Sprintf("set %d %s", set, field)
}

// searchKindsAsked is the kinds set ranks - each of searchIndexedKinds whose bit it leaves
// clear - as a request names them in its kind parameters. A request naming all five runs set 0,
// as one naming none does, and searchNoKind ranks no kind, so no request runs it
// (parseSearchKinds).
func searchKindsAsked(set searchKinds) []string {
	var asked []string
	for index, kind := range searchIndexedKinds {
		if set&(1<<index) == 0 {
			asked = append(asked, kind)
		}
	}
	return asked
}

// TestEverySearchStatementRunsInsideItsBoundedTransaction holds R1 over its class. Each text a
// search runs - the keyword statement and the three meaning statements meaningStatementFor picks
// from, in each of the 32 sets of kinds searchKinds.statements builds them for, the BM25 read
// each runs before it (readBM25) and the capped count after that read (countBM25), run inside a
// bounded transaction. The tracer checks each backend's earlier settings (unboundedBecause),
// including the connection check, the remaining timeout between the BM25 read and the count, and
// the one between the count and the statement.
//
// It holds that in one search of each shape a search takes: keywords only; keywords because no
// embedder answered; meaning over every project; meaning over one project once the embeddings
// project_key fill is done; meaning joined, for a filtered search; and a phrase, by keywords and by
// meaning, each of which takes the exact read first, as every query does.
//
// And it holds that for every set of kinds. The scan tests above
// (TestKeywordScanAppliesTheBoundAndTheConnectionCheckToItsTransaction and
// TestMeaningScanAppliesTheServersBoundToItsTransaction) read their respective scan settings once
// each and not once per set: a scan takes no set of kinds, so its settings are the same whichever
// set's statement then runs in it. Which
// statement runs in it is what depends on the set, and the request's kind parameters alone choose
// that (parseSearchKinds), so the proof for each set is this test's. It names each of the 122
// texts the sets build by the first set and field that builds it (`set 5 meaningScoped`), and
// each set's BM25 read and count. For each set it runs each shape, using runSearch directly for
// searchNoKind, which no request names. Its BM25 read and its count are set 0's texts.
//
// Three sets rank no kind whose meaning arm the present runs: documents, comments, or both
// (searchMeaningUnindexedKinds). Their meaning statements read only the windows of the items
// their keyword arms keep (searchOwnWindowLegs), which no project scope alters, so each of them
// builds one text for meaningEvery, meaningScoped and meaningJoined, which this test names by
// the first of those fields: 128 fields and 122 texts. Every text and each BM25 read and count
// must run inside its bounded transaction in one of its searches.
//
// Each search is also held to the statement it names, the read and the count before it (the
// capped count, or for a search by keywords here the count of the read's own candidates), and the
// number of times it runs each, and to the answer that says which shape it was (degraded), so a
// fixture that stopped reaching a shape fails rather than passing on statements it never ran.
func TestEverySearchStatementRunsInsideItsBoundedTransaction(t *testing.T) {
	t.Parallel()
	// The second word matches nothing; BM25 must find the first in one pass.
	const degradedQuery, anyWordQuery, phraseQuery = "lighthouse keeper", "lighthouse zzzabsent", `"keeper logs"`
	embedder := refusingQueryEmbedder{fakeEmbedder: &fakeEmbedder{vectors: map[string][]float32{anyWordQuery: queryVector()}}, refused: degradedQuery}
	statements := &backendStatements{}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, tracer: statements})
	issue := createInteractionIssue(t, handler, "BOUND", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	processAllPending(t, database, embedder)
	RefreshEverySearchTermStats(context.Background(), database.Pool)
	recordEmbeddingProjectKeyFill(t, database, true)

	// texts names every text of every set by the first field that builds it. A set that ranks no
	// kind whose meaning arm the present runs builds one text for its three meaning fields of one
	// project form (searchOwnWindowLegs), so it names two fewer texts than fields; any other text
	// two statements shared would be named for one of them alone, so the count of distinct texts is
	// held.
	sets := len(searchStatementsByKinds)
	texts := map[string]string{}
	want := 0
	for set := range searchKinds(sets) {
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
	// reads names every set's bm25 read on each path, set 0's for searchNoKind too, whose read is
	// set 0's text. A search of every project that names no other narrowing reads wide, and one
	// narrowed by an author reads narrow, as does one of the fixture's project, which has no share:
	// the test database's search_items has no statistics (searchBM25PathFor).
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
	// counts names every set's capped count (countBM25), set 0's for searchNoKind too, as reads
	// names its reads, and countOf is the count a search runs after each read, on either path: its
	// set's.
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
	// owns names every set's count of the read's own candidates, which a search by keywords runs
	// in place of the capped count after a complete read or the capped read (countBM25), as counts
	// names the capped counts, and ownOf is the one it runs after each read.
	owns, ownOf := map[string]string{}, map[string]string{}
	for set := range searchKinds(sets) {
		own := set.statements()
		for path := range searchBM25Paths {
			ownOf[own.bm25Read[path]] = own.bm25Own
		}
		if owns[own.bm25Own] == "" {
			owns[own.bm25Own] = searchSetStatementName(set, "bm25Own")
		}
	}
	if len(owns) != sets-1 || owns[""] != "" {
		t.Fatalf("the %d sets of kinds build %d distinct counts of the read's own candidates (%v), want %d", sets, len(owns),
			slices.Collect(maps.Values(owns)), sets-1)
	}

	// over is a search the route serves, on path with query, as alice. direct is a search of
	// parameters through runSearch, the route's own entry point, which is how a set no request
	// names is run, on a context that holds the viewer its parameters name for its transaction to
	// read (snapshotViewerOf).
	over := func(path string, query url.Values) func(*testing.T) displaymodel.SearchResponse {
		return func(t *testing.T) displaymodel.SearchResponse {
			t.Helper()
			return searchResponseOn(t, handler, path, query.Encode())
		}
	}
	direct := func(parameters searchParameters) func(*testing.T) displaymodel.SearchResponse {
		return func(t *testing.T) displaymodel.SearchResponse {
			t.Helper()
			served := directServer(deps)
			response, err := served.runSearch(withHeldViewer(context.Background(), parameters.viewer), directSearchOrigin(), parameters)
			// The search's record is stored on the direct server's own background work, which no
			// cleanup waits for, so the run waits for it before the database it writes can close.
			served.detached.Wait()
			if err != nil {
				t.Fatalf("run the search %+v: %v", parameters, err)
			}
			return response
		}
	}
	type searchShape struct {
		name      string
		search    func(*testing.T) displaymodel.SearchResponse
		statement string
		read      string
		degraded  bool
	}
	every := searchKinds(0).statements()
	wide, narrow := every.bm25Read[searchBM25Wide], every.bm25Read[searchBM25Narrow]
	shapes := []searchShape{
		{"keyword, keywords only", over("/api/v1/search/results",
			url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}}), every.keyword, wide, false},
		{"keyword, keywords only, one project", over("/api/v1/search/results",
			url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}, "project": {"BOUND"}}), every.keyword, narrow, false},
		{"keyword, degraded because no embedder answered", over("/api/v1/search",
			url.Values{"q": {degradedQuery}}), every.keyword, wide, true},
		{"meaning, every project", over("/api/v1/search",
			url.Values{"q": {"lighthouse"}}), every.meaningEvery, wide, false},
		{"meaning, one project with the fill done", over("/api/v1/search",
			url.Values{"q": {"lighthouse"}, "project": {"BOUND"}}), every.meaningScoped, narrow, false},
		{"meaning, joined for a filtered search", over("/api/v1/search/results",
			url.Values{"q": {"lighthouse"}, "author": {"alice"}}), every.meaningJoined, narrow, false},
		{"keyword, any word", over("/api/v1/search/results",
			url.Values{"q": {anyWordQuery}, "keywords_only": {"true"}}), every.keyword, wide, false},
		{"meaning, any word", over("/api/v1/search",
			url.Values{"q": {anyWordQuery}}), every.meaningEvery, wide, false},
		{"keyword, a phrase", over("/api/v1/search/results",
			url.Values{"q": {phraseQuery}, "keywords_only": {"true"}}), every.keyword, narrow, false},
		{"meaning, a phrase", over("/api/v1/search",
			url.Values{"q": {phraseQuery}}), every.meaningEvery, narrow, false},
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
				searchShape{name + ", meaning, one project with the fill done", direct(scoped), own.meaningScoped, narrow, false},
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
			searchShape{name + ", meaning, one project with the fill done",
				over("/api/v1/search", query(url.Values{"project": {"BOUND"}})), own.meaningScoped, narrow, false},
			searchShape{name + ", meaning, joined for a filtered search",
				over("/api/v1/search/results", query(url.Values{"author": {"alice"}})), own.meaningJoined, narrow, false},
		)
	}

	// covered is every text that ran inside its bounded transaction in one of the searches.
	covered := map[string]bool{}
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			mark := len(statements.statements())
			response := shape.search(t)
			if (response.Degraded != "") != shape.degraded {
				t.Fatalf("the search answered degraded=%q, want degraded %v: the fixture no longer reaches this shape",
					response.Degraded, shape.degraded)
			}
			if strings.HasSuffix(shape.name, ", any word") && !slices.ContainsFunc(response.Results, func(hit displaymodel.SearchResult) bool {
				return hit.Kind == "issue" && hit.ID == issue.Key
			}) {
				t.Fatalf("the any-word search did not find issue %s: %+v", issue.Key, response.Results)
			}
			seen := statements.statements()
			ran := map[string]int{}
			readAt, countAt := -1, -1
			// A search by keywords runs its exact pass under the exact pass's 3 s bound
			// (searchBM25ExactBound), or 4.5 s for a search naming one project
			// (searchBM25ScopedExactBound). A search by meaning, whose embedding failed too, runs under
			// the statement bound, and its bm25 read under the keyword half's (searchReadScan), the same
			// 4.5 s on every server the deployment builds. Each runs in a transaction its
			// transaction_timeout ends within 5 s (searchTransactionBoundSettings). A search by keywords
			// runs the count of its read's own candidates in place of the capped count: its exact read of
			// the fixture's two items holds every match (countBM25).
			keywords := strings.HasSuffix(texts[shape.statement], " "+searchKeywordField) && !shape.degraded
			bounds := append([]string{searchBoundSetting, searchClientConnectionCheck, searchKeywordBoundSetting}, searchTransactionBoundSettings...)
			if keywords {
				exact := searchBM25ExactBound
				if strings.HasSuffix(shape.name, ", one project") {
					exact = searchBM25ScopedExactBound
				}
				bounds = []string{store.StatementTimeoutSetting(exact), searchClientConnectionCheck,
					`set local transaction_timeout = 0`, `set local transaction_timeout = ` +
						strconv.FormatInt((exact+searchTransactionMargin).Milliseconds(), 10)}
			}
			for at := mark; at < len(seen); at++ {
				name, ok := texts[seen[at].sql]
				if !ok {
					if name, ok = reads[seen[at].sql]; ok {
						readAt = at
					} else if name, ok = counts[seen[at].sql]; ok {
						countAt = at
					} else if name, ok = owns[seen[at].sql]; ok {
						countAt = at
					} else {
						continue
					}
				}
				ran[name]++
				if why := unboundedBecause(seen, at, false, bounds[0], bounds[1:]...); why != "" {
					t.Errorf("%s, run %d of this search: %s", name, ran[name], why)
				} else {
					covered[name] = true
				}
				var why string
				switch {
				case counts[seen[at].sql] != "" || owns[seen[at].sql] != "":
					why = boundLeftBetween(seen, readAt, at, searchReadName)
				case seen[at].sql == shape.statement:
					why = boundLeftBetween(seen, countAt, at, searchCountName)
				}
				if why != "" {
					t.Errorf("%s, run %d of this search: %s", name, ran[name], why)
				}
			}
			want := map[string]int{texts[shape.statement]: 1, reads[shape.read]: 1, counts[countOf[shape.read]]: 1}
			if keywords {
				want = map[string]int{texts[shape.statement]: 1, reads[shape.read]: 1, owns[ownOf[shape.read]]: 1}
			}
			if !maps.Equal(ran, want) {
				t.Fatalf("the search ran %v of search's %d statements, %d reads and %d counts, want %v", ran, len(texts), len(reads), len(counts), want)
			}
		})
	}
	for set := range searchKinds(sets) {
		for _, field := range set.statements().fields() {
			if name := texts[field.text]; !covered[name] {
				t.Errorf("%s (%s) ran inside its bounded transaction in none of this test's searches, so nothing here holds it to its bound",
					searchSetStatementName(set, field.name), name)
			}
		}
	}
	for _, name := range slices.Concat(slices.Collect(maps.Values(reads)), slices.Collect(maps.Values(counts)), slices.Collect(maps.Values(owns))) {
		if !covered[name] {
			t.Errorf("%s ran inside its bounded transaction in none of this test's searches, so nothing here holds it to its bound", name)
		}
	}
}

// boundLeftBetween says why the statement at position at of seen, a search of the present's capped
// count or page statement, was not bounded by what is left of its transaction's bound after the
// statement before it at from, which from names, on the same backend, and is empty when it was: the
// setting of what is left (searchStatementLeft), alone or at the end of a message, after from, and
// after it nothing but `set local` settings other than a statement_timeout before the statement.
// Postgres reads what is left as it runs that setting, until the end of the bound the transaction
// recorded at its begin (searchDeadlineSetting), so the read, the count, the wait for the query
// embedding and the page statement together run within the one bound. from is -1 where no such
// statement ran before this one: every search of the present runs its read, then its count, before
// its page statement, which takes both answers as its arguments, so a statement with none before it
// is refused. A statement_timeout set after what is left replaces it with a bound of its own, and a
// statement run after it spends time the statement's own bound then does not count.
func boundLeftBetween(seen []backendStatement, fromAt, at int, from string) string {
	if fromAt < 0 {
		return "the statement ran before " + from + ", whose answer it takes"
	}
	pid := seen[at].pid
	if seen[fromAt].pid != pid {
		return fmt.Sprintf("%s ran on backend %d and the statement on %d", from, seen[fromAt].pid, pid)
	}
	left := -1
	// A reset and what is left are sent together, so examine each part of the message.
	for between := fromAt + 1; between < at; between++ {
		if seen[between].pid != pid {
			continue
		}
		for _, part := range strings.Split(seen[between].sql, "; ") {
			switch {
			case part == searchStatementLeft:
				left = between
			case left >= 0 && (!strings.HasPrefix(part, "set local ") || strings.HasPrefix(part, "set local statement_timeout")):
				return fmt.Sprintf("the transaction ran %.80q between the setting of what is left of its bound and the statement", part)
			}
		}
	}
	if left < 0 {
		return fmt.Sprintf("the transaction set no statement_timeout of what is left of its bound (searchStatementLeft) between %s and the statement", from)
	}
	return ""
}

// boundLeftBetween refuses a statement that ran before the statement whose answer it takes, a
// bound the server counted on its own clock in place of what is left of the transaction's, a whole
// bound set after what is left, what is left set on another backend, a statement after the count
// with nothing left set after the count, and a statement run between what is left and the
// statement, and passes what is left set at the end of the read's plan reset (endBM25Read) and in
// the page statement's pipeline after the count (queryWithin). Each row is the statements as
// TestEverySearchStatementRunsInsideItsBoundedTransaction records them, with the positions it
// passes: the earlier statement's, -1 where none came before the statement, and the statement's.
func TestBoundLeftBetweenRefusesAPageBeforeTheReadAndAFreshBound(t *testing.T) {
	t.Parallel()
	const read, count, page, other = "bm25 read", "capped count", "page statement", "another statement"
	reset := searchBM25ReadPlanReset + "; "
	cases := []struct {
		name       string
		seen       []backendStatement
		fromAt, at int
		from       string
		refuse     bool
	}{
		{"what the read left", []backendStatement{{1, read}, {1, reset + searchStatementLeft}, {1, page}}, 0, 2, searchReadName, false},
		{"the page before the read", []backendStatement{{1, page}, {1, read}, {1, reset + searchStatementLeft}}, -1, 0, searchReadName, true},
		{"a bound the server counted on its own clock", []backendStatement{{1, read}, {1, reset + store.StatementTimeoutSetting(SearchStatementBound-time.Millisecond)}, {1, page}}, 0, 2, searchReadName, true},
		{"a fresh whole bound after what is left", []backendStatement{{1, read}, {1, reset + searchStatementLeft}, {1, store.StatementTimeoutSetting(SearchStatementBound)}, {1, page}}, 0, 3, searchReadName, true},
		{"what is left set on another backend", []backendStatement{{1, read}, {2, reset + searchStatementLeft}, {1, page}}, 0, 2, searchReadName, true},
		{"what the count left, in the page statement's pipeline", []backendStatement{{1, read}, {1, reset + searchStatementLeft}, {1, searchStatementLeft}, {1, count}, {1, searchStatementLeft}, {1, searchStatementLeft}, {1, page}}, 3, 6, searchCountName, false},
		{"nothing left set after the count", []backendStatement{{1, read}, {1, reset + searchStatementLeft}, {1, searchStatementLeft}, {1, count}, {1, page}}, 3, 4, searchCountName, true},
		{"a statement between what is left and the page", []backendStatement{{1, read}, {1, reset + searchStatementLeft}, {1, count}, {1, searchStatementLeft}, {1, other}, {1, page}}, 2, 5, searchCountName, true},
	}
	for _, c := range cases {
		if why := boundLeftBetween(c.seen, c.fromAt, c.at, c.from); (why != "") != c.refuse {
			t.Errorf("%s: boundLeftBetween answered %q; want a refusal: %t", c.name, why, c.refuse)
		}
	}
}

// A search at a cut runs its statements in transactions beginKeywordRead and beginMeaningRead open,
// under its bound and the same connection check as a search of the present. The keyword scan's
// bound is the keyword half's (searchKeywordBound), and the meaning scan's searchCutBound less what a
// search at a cut keeps for the keyword statement its meaning timeout falls back to
// (searchKeywordBudgetAtACut, searchBoundsAtACut). At a cut the store refuses the list of
// statements beginSearchScan sends the settings in at the present (asof.Bind), so it sends each of
// them in an Exec of its own there: a scan whose settings went in one Exec would fail to begin
// here. Each scan is run on a context that carries a cut, and the bound and the check are read
// with `show` inside it, the meaning scan's two index settings with them, and the server's own
// defaults on the pool after it: every setting is local to the transaction.
func TestSearchScansAtACutApplyTheBoundAndTheConnectionCheck(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	defaultTimeout, defaultCheck := showSearchScanSettings(t, database.Pool, "before the scans at a cut")
	if defaultTimeout == shownStatementTimeout(t, database.Pool, SearchStatementBound) || defaultCheck == "1s" {
		t.Fatalf("statement_timeout = %q and client_connection_check_interval = %q on the pool before any scan, "+
			"want defaults other than the scan's, or this test reads nothing", defaultTimeout, defaultCheck)
	}
	cut := databaseCut(t, database)
	atCut := asof.WithCut(context.Background(), cut)
	cutSearch := searchParameters{text: "orrery", project: "ORRERY", limit: searchDefaultLimit, viewer: everyProjectViewer,
		versions: &store.TextVersions{Cut: cut.Time()}}
	served := directServer(deps)
	for _, scan := range []struct {
		name    string
		run     func(context.Context, searchRead) error
		bound   string
		meaning bool
	}{
		{"keyword", func(ctx context.Context, read searchRead) error {
			return served.beginKeywordRead(ctx, cutSearch, searchKeywordBound, read)
		}, shownStatementTimeout(t, database.Pool, searchKeywordBound), false},
		{"meaning", func(ctx context.Context, read searchRead) error {
			bound, _ := served.searchBounds(ctx)
			return served.beginMeaningRead(ctx, cutSearch, bound, read)
		}, shownStatementTimeout(t, database.Pool, searchCutBound-searchKeywordBudgetAtACut), true},
	} {
		t.Run(scan.name, func(t *testing.T) {
			if err := scan.run(atCut, func(ctx context.Context, tx pgx.Tx, _ time.Time) error {
				if timeout, check := showSearchScanSettings(t, tx, "inside the "+scan.name+" scan at a cut"); timeout != scan.bound || check != "1s" {
					t.Fatalf("statement_timeout = %q and client_connection_check_interval = %q in the %s statement's "+
						"transaction at a cut, want %s and 1s", timeout, check, scan.name, scan.bound)
				}
				if scan.meaning {
					var efSearch, iterativeScan string
					if err := tx.QueryRow(ctx, `select current_setting('hnsw.ef_search'), current_setting('hnsw.iterative_scan')`).
						Scan(&efSearch, &iterativeScan); err != nil {
						t.Fatalf("read the index settings of the meaning scan at a cut: %v", err)
					}
					if efSearch != "400" || iterativeScan != "relaxed_order" {
						t.Fatalf("hnsw.ef_search = %q and hnsw.iterative_scan = %q at a cut, want 400 and relaxed_order", efSearch, iterativeScan)
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("run the %s scan at a cut: %v", scan.name, err)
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
//
// A meaning search naming the issue's project also reads the embeddings project_key fill's
// progress first, inside a savepoint of the statement's own transaction and under the same bound
// (embeddingProjectKeysFilled). The bound can end that read's SAVEPOINT, its ROLLBACK TO or its
// RELEASE as well as the statement, which leaves the transaction aborted; the search still answers
// the 503 that names the bound, not the aborted transaction's error.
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
	// The same search at the cut answers unmarked while nothing is held: what the answer below
	// is marked with is the meaning statement the server ended, and not a broken fixture.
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

// keywordStatementAtACutHeld is the longest
// TestASearchAtACutGivesItsKeywordFallbackTheSecondsOneSecondCutsOff holds the keyword statement
// at the cut once Postgres shows it waiting: 3 s, about what that statement took on production
// (2.9 s, searchKeywordBudgetAtACut), past the 1 s a search of the present gives its fallback and
// inside the keyword half's bound a search at a cut gives it.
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
// statement is told by its text, bound to the cut as the store sends it, and its backend by the
// tracer (statementTrace); a keywords-only search at the cut shows the text is the one the
// fallback runs.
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
	// A search of one word with no kind and no filter ranks first (ranksFirstAtACut).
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

// statementWaitsOrSearchAnswers waits until the backend that runs the statement whose text
// is sql, among the statements trace recorded from mark on, waits on a lock (searchBackendState,
// read in this test's own database), and answers that backend; or until the search answers on
// answered first, as one whose fallback a short budget ended may before the wait is read, and
// answers its answer.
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

// holdWaitingKeywordStatement holds the keyword statement statementWaitsOrSearchAnswers
// saw waiting for held, or until the search answers on answered, then lets it run (release), and
// answers the search's answer: answer where the search answered before the statement waited, and
// otherwise the one it gives, which a failure names what.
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

// TestEverySearchStatementAtACutRunsInsideItsBoundedTransaction holds R1 over the statements a
// search at a cut runs, searchAsOfQuery, searchAsOfMeaningQuery and searchAsOfMeaningScopedQuery,
// as TestEverySearchStatementRunsInsideItsBoundedTransaction holds it over search's own: each text,
// for each of the 32 sets of kinds and for a search that ranks first and one that reads whole,
// runs inside a transaction that, after its begin, ran its bound, the 1 s check that the client is
// still connected, and the transaction bound that ends it within 5 s (searchTransactionBoundSettings).
// The bound is the keyword half's for a keyword statement (searchKeywordBound), and for a meaning
// statement searchCutBound less what a search at a cut keeps for the keyword statement its meaning
// timeout falls back to (searchBoundsAtACut). At a cut beginSearchScan sends each setting in an
// Exec of its own, so they are read across the setting statements after the begin
// (unboundedBecause, apart). The store binds each statement at a cut to
// the cut (asof.Bind), so the text the tracer records is the bound one, which this test makes the
// same way. The embeddings project_key fill is recorded done, so a meaning search at the cut naming
// the project runs the scoped statement (meaningStatementAtACut).
//
// For every set it runs six searches at the cut naming the kinds that set ranks: keywords only,
// meaning, and meaning naming the project, each with no filter, which ranks first, and narrowed by
// its author, which reads whole. searchNoKind's six run through runSearch with that set and the
// cut in their parameters and on their context, since no request names that set. Each search is
// held to the one text it names, run once, and the test ends by requiring that each of the 184
// texts ran inside its bounded transaction. A set that names documents, comments or both and no
// other kind, and searchNoKind, has no meaning arm at a cut, so its meaning searches run its
// keyword statement with the query inlined, under the keyword bound: those four sets build four
// texts each, the keyword statement and its inlined form, each ranking first and reading whole,
// and the other 28 sets six each (28 × 6 + 4 × 4).
func TestEverySearchStatementAtACutRunsInsideItsBoundedTransaction(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	statements := &backendStatements{}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, tracer: statements})
	const project = "CUTR1"
	issue := createInteractionIssue(t, handler, project, "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	recordEmbeddingProjectKeyFill(t, database, true)
	searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	processAllPending(t, database, embedder)
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	fillTextVersionsPast(t, database, cut)
	versions := store.TextVersions{Cut: cut.Time()}

	// The six readings of a set: the keyword, the meaning or the scoped meaning statement, built
	// for a search that ranks first or for one that reads whole.
	type reading struct {
		name                        string
		meaning, ranksFirst, scoped bool
	}
	readings := []reading{
		{"keyword ranking first", false, true, false},
		{"keyword reading whole", false, false, false},
		{"meaning ranking first", true, true, false},
		{"meaning reading whole", true, false, false},
		{"meaning of one project ranking first", true, true, true},
		{"meaning of one project reading whole", true, false, true},
	}
	sets := len(searchStatementsByKinds)
	// textAt holds each set's texts, one for each reading in the order of readings, each built and
	// bound to the cut once for every lookup below. A set with no meaning arm at a cut builds its
	// keyword statement for its meaning readings, inlined, as runSearch routes those searches.
	textAt := make([][]string, sets)
	for set := range searchKinds(sets) {
		for _, of := range readings {
			meaning := of.meaning && set|searchMeaningUnindexedKinds != searchNoKind
			statement := searchAsOfKeywordQuery(versions, of.ranksFirst, set, of.meaning)
			if meaning {
				statement = searchAsOfMeaningQuery(versions, of.ranksFirst, set)
			}
			if meaning && of.scoped {
				statement = searchAsOfMeaningScopedQuery(versions, of.ranksFirst, set)
			}
			bound, err := asof.Bind(statement, cut)
			if err != nil {
				t.Fatalf("bind set %d %s to the cut: %v", set, of.name, err)
			}
			textAt[set] = append(textAt[set], bound)
		}
	}
	// texts names each text by the first reading that builds it and holds it to the
	// statement_timeout setting of its own.
	texts := map[string]struct{ name, bound string }{}
	want := 0
	for set := range searchKinds(sets) {
		if set|searchMeaningUnindexedKinds == searchNoKind {
			want += 4
		} else {
			want += len(readings)
		}
		for index, of := range readings {
			text := textAt[set][index]
			if _, named := texts[text]; named {
				continue
			}
			bound := searchKeywordBoundSetting
			if of.meaning && set|searchMeaningUnindexedKinds != searchNoKind {
				bound = searchMeaningBoundAtACutSetting
			}
			texts[text] = struct{ name, bound string }{fmt.Sprintf("set %d %s", set, of.name), bound}
		}
	}
	if len(texts) != want {
		t.Fatalf("the %d sets of kinds build %d distinct texts at the cut, want %d", sets, len(texts), want)
	}

	over := func(path string, query url.Values) func(*testing.T) displaymodel.SearchResponse {
		return func(t *testing.T) displaymodel.SearchResponse {
			t.Helper()
			query.Set(asOfParameter, cut.String())
			return searchResponseOn(t, handler, path, query.Encode())
		}
	}
	direct := func(parameters searchParameters) func(*testing.T) displaymodel.SearchResponse {
		return func(t *testing.T) displaymodel.SearchResponse {
			t.Helper()
			parameters.versions = &versions
			served := directServer(deps)
			response, err := served.runSearch(asof.WithCut(withHeldViewer(context.Background(), parameters.viewer), cut), directSearchOrigin(), parameters)
			// The search's record is stored on the direct server's own background work, which no
			// cleanup waits for, so the run waits for it before the database it writes can close.
			served.detached.Wait()
			if err != nil {
				t.Fatalf("run the search %+v at the cut: %v", parameters, err)
			}
			return response
		}
	}
	type searchAtACut struct {
		name   string
		search func(*testing.T) displaymodel.SearchResponse
		text   string
	}
	var searches []searchAtACut
	for set := range searchKinds(sets) {
		name := func(of reading) string { return fmt.Sprintf("set %d, %s", set, of.name) }
		if set == searchNoKind {
			every := searchParameters{text: "lighthouse", kinds: set, limit: searchDefaultLimit, viewer: everyProjectViewer}
			keywords, keywordsWhole, meaningWhole, scoped, scopedWhole := every, every, every, every, every
			keywords.keywordsOnly = true
			keywordsWhole.keywordsOnly, keywordsWhole.author = true, "alice"
			meaningWhole.author = "alice"
			scoped.project = project
			scopedWhole.project, scopedWhole.author = project, "alice"
			for index, parameters := range []searchParameters{keywords, keywordsWhole, every, meaningWhole, scoped, scopedWhole} {
				searches = append(searches, searchAtACut{name(readings[index]) + ", which no request names", direct(parameters), textAt[set][index]})
			}
			continue
		}
		kinds := searchKindsAsked(set)
		query := func(more url.Values) url.Values {
			more["q"], more["kind"] = []string{"lighthouse"}, kinds
			return more
		}
		searches = append(searches,
			searchAtACut{name(readings[0]), over("/api/v1/search/results", query(url.Values{"keywords_only": {"true"}})), textAt[set][0]},
			searchAtACut{name(readings[1]), over("/api/v1/search/results", query(url.Values{"keywords_only": {"true"}, "author": {"alice"}})), textAt[set][1]},
			searchAtACut{name(readings[2]), over("/api/v1/search", query(url.Values{})), textAt[set][2]},
			searchAtACut{name(readings[3]), over("/api/v1/search/results", query(url.Values{"author": {"alice"}})), textAt[set][3]},
			searchAtACut{name(readings[4]), over("/api/v1/search", query(url.Values{"project": {project}})), textAt[set][4]},
			searchAtACut{name(readings[5]), over("/api/v1/search/results", query(url.Values{"project": {project}, "author": {"alice"}})), textAt[set][5]},
		)
	}

	// covered is every text that ran inside its bounded transaction in one of the searches.
	covered := map[string]bool{}
	for _, search := range searches {
		t.Run(search.name, func(t *testing.T) {
			mark := len(statements.statements())
			response := search.search(t)
			if response.Degraded != "" {
				t.Fatalf("the search at the cut answered degraded=%q, want not degraded: the fixture no longer reaches this shape",
					response.Degraded)
			}
			seen := statements.statements()
			ran := map[string]int{}
			for at := mark; at < len(seen); at++ {
				text, ok := texts[seen[at].sql]
				if !ok {
					continue
				}
				name := text.name
				ran[name]++
				if why := unboundedBecause(seen, at, true, text.bound, append([]string{searchClientConnectionCheck}, searchTransactionBoundSettings...)...); why != "" {
					t.Errorf("%s, run %d of this search: %s", name, ran[name], why)
				} else {
					covered[name] = true
				}
			}
			if want := map[string]int{texts[search.text].name: 1}; !maps.Equal(ran, want) {
				t.Fatalf("the search ran %v of the %d texts at the cut, want %v", ran, len(texts), want)
			}
		})
	}
	for set := range searchKinds(sets) {
		for index := range readings {
			if name := texts[textAt[set][index]].name; !covered[name] {
				t.Errorf("%s ran inside its bounded transaction in none of this test's searches, so nothing here holds it to its bound", name)
			}
		}
	}
}

// statementTraceEvent is one statement a traced pool started or ended (statementTrace): the backend it
// ran on (conn.PgConn().PID()), its text, and at its end the error it ended with.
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

// statementTraceKey carries a statement's start from TraceQueryStart to its TraceQueryEnd, and from
// TracePrepareStart to its TracePrepareEnd, which pgx calls with the context the start answered.
type statementTraceKey struct{}

// statementTraceBatch is a batch statementTrace saw start: its backend, and its statements that
// have not ended, in the batch's order.
type statementTraceBatch struct {
	pid  uint32
	open []string
}

// statementTraceBatchKey carries a batch from TraceBatchStart to its TraceBatchQuery and
// TraceBatchEnd calls, which pgx makes with the context TraceBatchStart answered.
type statementTraceBatchKey struct{}

// statementTraceHold is a hold statementTrace makes on the goroutine that runs a statement: the first
// statement to reach it says so (reached), and every statement it holds goes on once the test
// releases it, or once the test ends.
type statementTraceHold struct {
	arrived, gate chan struct{}
	arrive, open  sync.Once
}

func newStatementTraceHold(t *testing.T) *statementTraceHold {
	hold := &statementTraceHold{arrived: make(chan struct{}), gate: make(chan struct{})}
	testcleanup.Add(t, hold.release)
	return hold
}

// reached is closed once a statement has reached the hold.
func (h *statementTraceHold) reached() <-chan struct{} { return h.arrived }

// wait marks the hold reached and waits until it is released.
func (h *statementTraceHold) wait() {
	h.arrive.Do(func() { close(h.arrived) })
	<-h.gate
}

// release lets every statement the hold holds, and every later one, go on.
func (h *statementTraceHold) release() { h.open.Do(func() { close(h.gate) }) }

// statementTrace records, in the order the pool's connections ran them, every statement started and
// ended on the pool it traces (testServerOptions.tracer). A batch's statements start together as
// pgx sends the batch and end one by one as their answers are read, and a statement the store
// prepares before its batch (store.Pipeline at a cut) starts first at its prepare, where Postgres
// parses it, and again in its batch. It can hold, on the goroutine that runs it, each statement of
// a text the test names at its start, before pgx sends it (holdStart), and the rollback that ends
// the transaction a statement of a named text ran in, once Postgres has rolled that transaction back
// and before its caller hears so (holdRollbackAfter): the caller then waits for its statement's
// answer as it would for a slow statement, while Postgres holds no lock or backend of it. A held
// start is recorded once it goes on, so the starts are recorded in the order Postgres received them.
type statementTrace struct {
	mu         sync.Mutex
	events     []statementTraceEvent
	starts     map[string]*statementTraceHold
	rollbacks  map[string]*statementTraceHold
	rollbackOf map[uint32]*statementTraceHold
}

func (s *statementTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, statementTraceKey{}, s.start(conn.PgConn().PID(), data.SQL))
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
		hold.wait()
	}
	s.end(started.pid, started.sql, data.Err)
}

func (s *statementTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	batch := &statementTraceBatch{pid: conn.PgConn().PID()}
	for _, queued := range data.Batch.QueuedQueries {
		s.start(batch.pid, queued.SQL)
		batch.open = append(batch.open, queued.SQL)
	}
	return context.WithValue(ctx, statementTraceBatchKey{}, batch)
}

func (s *statementTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	batch, _ := ctx.Value(statementTraceBatchKey{}).(*statementTraceBatch)
	batch.open = batch.open[1:]
	s.end(batch.pid, data.SQL, data.Err)
}

// TraceBatchEnd ends, with the batch's error, each statement of the batch that error kept from
// answering: the description pgx sends before the batch parses each statement its connection has
// not described, and a statement that waits on a lock there ends there.
func (s *statementTrace) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	batch, _ := ctx.Value(statementTraceBatchKey{}).(*statementTraceBatch)
	for _, sql := range batch.open {
		s.end(batch.pid, sql, data.Err)
	}
	batch.open = nil
}

func (s *statementTrace) TracePrepareStart(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	return context.WithValue(ctx, statementTraceKey{}, s.start(conn.PgConn().PID(), data.SQL))
}

// TracePrepareEnd ends a statement whose prepare failed, which then runs in no batch.
func (s *statementTrace) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareEndData) {
	if data.Err != nil {
		started, _ := ctx.Value(statementTraceKey{}).(statementTraceEvent)
		s.end(started.pid, started.sql, data.Err)
	}
}

// start holds a statement of text sql on backend pid where holdStart names its text, marks that
// backend's next rollback where holdRollbackAfter names it, and records the statement's start once
// it goes on.
func (s *statementTrace) start(pid uint32, sql string) statementTraceEvent {
	started := statementTraceEvent{pid: pid, sql: sql}
	s.mu.Lock()
	hold := s.starts[sql]
	if rollback := s.rollbacks[sql]; rollback != nil {
		s.rollbackOf[pid] = rollback
	}
	s.mu.Unlock()
	if hold != nil {
		hold.wait()
	}
	s.mu.Lock()
	s.events = append(s.events, started)
	s.mu.Unlock()
	return started
}

func (s *statementTrace) end(pid uint32, sql string, err error) {
	s.mu.Lock()
	s.events = append(s.events, statementTraceEvent{ended: true, pid: pid, sql: sql, err: err})
	s.mu.Unlock()
}

// holdStart holds each statement of text sql at its start, before pgx sends it.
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

// holdRollbackAfter holds the rollback of each transaction that runs a statement of text sql, at
// the rollback's end: Postgres has ended that transaction, and the code that rolled it back waits.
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

// recorded is a copy of what s has recorded so far.
func (s *statementTrace) recorded() []statementTraceEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

// statementTraceAt is the position in events of the first start of a statement of text sql, or of
// its first end where ended is true, and -1 where there is none.
func statementTraceAt(events []statementTraceEvent, sql string, ended bool) int {
	return slices.IndexFunc(events, func(event statementTraceEvent) bool { return event.sql == sql && event.ended == ended })
}

// searchTimeoutBefore is the bound on the statements of the transaction of the statement whose
// start is at position at of events, which the statement runs under what is left of
// (queryWithin): the newest setting (store.StatementTimeoutSetting) its own backend started before
// it and after that transaction's begin, which beginSearchScan sends after each begin, first of a
// batch at a cut (store.Pipeline) and first of a list at the present. False where that transaction
// set none: the walk stops at the begin, as unboundedBecause's does, so a transaction that set no
// bound does not read the bound an earlier transaction on the same backend set.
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

// searchBackendState is the state pg_stat_activity shows for backend pid of the test's own
// database, with whether it waits on a lock (lockwaittest.Waiting); gone where no such backend is
// left. The read runs on a connection of the server's own pool, which can be pid's once the
// server has let it go: that backend then runs the read itself, and shows reading.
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

// hedgeQuery is the word a hedge world's searches send: the issue's title holds it, so the keyword
// statement finds the issue, and its query embedding is the issue's nearest, so the meaning
// statement finds the issue too.
const hedgeQuery = "navigation"

// hedgeWorld is a server whose searches of the present hedge after hedgeAfter
// (Deps.SearchHedgeAfter, DISPATCH_SEARCH_HEDGE_AFTER; zero is none, the deployment that has not
// set it), on a pool its trace records, with one issue that hedgeQuery finds by keywords and by
// meaning.
type hedgeWorld struct {
	handler  http.Handler
	database *store.Store
	served   *server
	trace    *statementTrace
	issue    string
}

func newHedgeWorld(t *testing.T, hedgeAfter time.Duration) *hedgeWorld {
	t.Helper()
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		hedgeQuery:                      queryVector(),
	}}
	trace := &statementTrace{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, tracer: trace, searchHedgeAfter: hedgeAfter})
	issue := createInteractionIssue(t, handler, "HEDGE", title, spec)
	processAllPending(t, database, embedder)
	return &hedgeWorld{handler: handler, database: database, served: served, trace: trace, issue: issue.Key}
}

// hedgeStatements are the two texts a hedge world's search runs: the meaning statement over every
// project and the keyword statement, each of the set that names no kind.
func hedgeStatements() (meaning, keyword string) {
	statements := searchKinds(0).statements()
	return statements.meaningEvery, statements.keyword
}

// search serves the world's search of hedgeQuery on ctx, on a goroutine of its own, and answers
// the channel its answer comes on.
func (w *hedgeWorld) search(ctx context.Context) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		w.handler.ServeHTTP(recorder, aliceSearch(ctx, "/api/v1/search", "q="+hedgeQuery))
		answered <- recorder
	}()
	return answered
}

// requireSearchAnswered fails the test unless answer is a 200 holding issue, marked degraded (""
// for a full answer).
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

// searchFallbackOn is the search_fallback the one request line logged holds past its first before
// lines names, empty where it names none.
func searchFallbackOn(t *testing.T, logged *logBuffer, before int) string {
	t.Helper()
	lines := accessLines(t, logged)[before:]
	if len(lines) != 1 {
		t.Fatalf("the search wrote %d request lines, want one:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	if shape, _ := horizontest.Field(lines[0], "search_shape"); shape != searchShapeMeaningEvery {
		t.Errorf("the request line names search_shape=%q, want %q, the meaning statement's: %s", shape, searchShapeMeaningEvery, lines[0])
	}
	fallback, _ := horizontest.Field(lines[0], "search_fallback")
	return fallback
}

// A hedged search of the present whose meaning statement runs past the hedge and past its bound
// answers its keyword hits, marked meaning_timeout, within its bound: the hedge started the keyword
// statement while the meaning statement still ran, in a transaction whose statement_timeout ends
// it by the meaning statement's bound, and the search answers once Postgres has ended the meaning
// statement, which the trace of the search's statements shows ended at its bound. The request
// line names the meaning statement's shape and search_fallback=keyword.
//
// The meaning statement is held (holdMeaningStatements), so its bound ends it; the keyword
// statement is not, and answers once the hedge sends it, milliseconds into the 1.9 s between the
// hedge and the bound. Without the hedge the keyword statement starts only after the meaning
// statement ended (TestASearchWithNoHedgeFallsBackAfterTheBound), which the order of the
// statements read here fails.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAHedgedSearchWhoseMeaningStatementRunsOutAnswersItsKeywordHitsWithinItsBound(t *testing.T) {
	const hedge, bound = 100 * time.Millisecond, 2 * time.Second
	w := newHedgeWorld(t, hedge)
	meaning, keyword := hedgeStatements()
	logged := captureLog(t)
	endSearchStatementsAt(t, w.served, bound)
	release := holdMeaningStatements(t, w.database)
	mark, before := len(w.trace.recorded()), len(accessLines(t, logged))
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
	if timeout, set := searchTimeoutBefore(events, keywordStarted); !set || timeout > bound-hedge {
		t.Errorf("the keyword statement ran under statement_timeout %s (set %t), want at most %s, what the %s bound leaves after the %s hedge",
			timeout, set, bound-hedge, bound, hedge)
	}
	if keywordEnded < 0 || events[keywordEnded].err != nil {
		t.Fatalf("the keyword statement ended at %d of the search's statements, want it answered: %+v", keywordEnded, events)
	}
	requireSearchAnswered(t, answer, contracts.SearchDegradedMeaningTimeout, w.issue)
	if fallback := searchFallbackOn(t, logged, before); fallback != searchFallbackKeyword {
		t.Errorf("the request line names search_fallback=%q, want %q", fallback, searchFallbackKeyword)
	}
}

// A hedged search of the present whose meaning statement answers after the hedge has started the
// keyword statement, and before its bound, answers the full meaning answer, unmarked, and cancels
// the keyword statement: the backend that ran it, read in pg_stat_activity, no longer runs it. The
// request line names search_fallback=keyword-cancelled.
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
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAHedgedSearchWhoseMeaningAnswersAfterTheHedgeAnswersInFullAndCancelsItsKeywordRead(t *testing.T) {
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
			// The first search runs with the hedge off. On a loaded runner its meaning statement can
			// run past the 100 ms hedge, and the control row leaves the keyword read that hedge starts
			// running; that read's statement could then reach the start hold below in place of the
			// measured search's, and the measured search would answer before its own hedge, naming no
			// fallback (#10274's merge-group run 50303898259).
			hedgeAfter := w.served.deps.SearchHedgeAfter
			w.served.deps.SearchHedgeAfter = 0
			healthy := searchBeforeTheBinaryDeadline(t, w.handler, aliceSearch(t.Context(), "/api/v1/search", "q="+hedgeQuery))
			requireSearchAnswered(t, healthy, "", w.issue)
			w.served.deps.SearchHedgeAfter = hedgeAfter
			endSearchStatementsAt(t, w.served, time.Hour)
			logged := captureLog(t)

			answerHeld := w.trace.holdRollbackAfter(t, meaning)
			startHeld := w.trace.holdStart(t, keyword)
			mark, before := len(w.trace.recorded()), len(accessLines(t, logged))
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
			if fallback := searchFallbackOn(t, logged, before); fallback != searchFallbackKeywordCancelled {
				t.Errorf("the request line names search_fallback=%q, want %q", fallback, searchFallbackKeywordCancelled)
			}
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

// keywordStatementHeldPastTheFallback is how long
// TestAHedgedSearchGivesItsKeywordStatementTheSecondsTheFallbackAfterTheBoundCutsOff holds the
// keyword statement once Postgres shows it waiting: 2 s, past the 1 s the fallback after the
// bound gives it (searchTimeoutFallbackBudget) and inside the 3 s the hedge leaves it there. It
// stands for a broad word's keyword statement, which took 3.7 s on production.
const keywordStatementHeldPastTheFallback = 2 * time.Second

// A hedged search gives its keyword statement the time its bound has left after the hedge, which
// outlasts a keyword statement that takes seconds; the fallback after the bound gives it 1 s.
// Both rows run the same search with its meaning statement held past its bound
// (holdMeaningStatements) and its keyword statement held, once Postgres shows it waiting on
// message_blocks (holdKeywordStatements), keywordStatementHeldPastTheFallback longer or until the
// search answers. The bound is the hedge plus 3 s. The hedged search answers the keyword hits
// marked meaning_timeout; the control, a server with no hedge (Deps.SearchHedgeAfter unset), cuts
// its 1 s fallback off and answers 503 SEARCH_TIMEOUT naming the meaning statement's bound.
//
//nolint:paralleltest // the hedged row holds its keyword statement keywordStatementHeldPastTheFallback (2 s) once Postgres shows it waiting, and the statement must still answer inside the 3 s its bound leaves after the hedge, a margin of under a second of wall clock that the tests beside it can take.
func TestAHedgedSearchGivesItsKeywordStatementTheSecondsTheFallbackAfterTheBoundCutsOff(t *testing.T) {
	const hedge = 100 * time.Millisecond
	bound := hedge + 3*time.Second
	if keywordStatementHeldPastTheFallback <= searchTimeoutFallbackBudget || keywordStatementHeldPastTheFallback >= bound-hedge {
		t.Fatalf("the keyword statement is held %s, want longer than the %s the fallback after the bound gives it and shorter than the %s the hedge leaves",
			keywordStatementHeldPastTheFallback, searchTimeoutFallbackBudget, bound-hedge)
	}
	_, keyword := hedgeStatements()
	for _, row := range []struct {
		name       string
		hedgeAfter time.Duration
		marked     bool
	}{
		{"the hedge", hedge, true},
		{"the control: no hedge, the fallback after the bound gives it 1 s", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newHedgeWorld(t, row.hedgeAfter)
			endSearchStatementsAt(t, w.served, bound)
			releaseMeaning := holdMeaningStatements(t, w.database)
			releaseKeyword := holdKeywordStatements(t, w.database)
			mark := len(w.trace.recorded())
			answered := w.search(context.Background())
			_, answer := statementWaitsOrSearchAnswers(t, w.database, w.trace, mark, keyword, answered)
			answer = holdWaitingKeywordStatement(t, answer, answered, keywordStatementHeldPastTheFallback, releaseKeyword, "the search to answer")
			releaseMeaning()
			if !row.marked {
				requireSearchTimedOut(t, answer, bound, w.issue)
				return
			}
			requireSearchAnswered(t, answer, contracts.SearchDegradedMeaningTimeout, w.issue)
		})
	}
}

// A search on a server that sets no hedge (Deps.SearchHedgeAfter zero, DISPATCH_SEARCH_HEDGE_AFTER
// unset, as every deployment that has not set it) runs its meaning statement alone under its whole
// bound, and then, where the bound ended it, the fallback after the bound.
//
// A meaning statement its bound ends is followed by one keyword statement, which starts only once
// the meaning statement has ended, under the 1 s of the fallback after the bound
// (searchTimeoutFallbackBudget), and whose hits are answered marked meaning_timeout, the request
// line naming search_fallback=keyword.
//
// A meaning answer that is slow runs no second statement: the search's meaning answer is held
// (statementTrace.holdRollbackAfter), and the same search on a hedged server, started after it with
// its answer held the same way, is waited on until its hedge starts its keyword statement
// (statementTrace.holdStart). The search with no hedge has then waited for its meaning answer longer
// than the hedged one had when its hedge started, and has started no keyword statement; let go, it
// answers in full, having run the meaning statement alone.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestASearchWithNoHedgeFallsBackAfterTheBound(t *testing.T) {
	meaning, keyword := hedgeStatements()
	t.Run("a meaning statement its bound ends", func(t *testing.T) {
		w := newHedgeWorld(t, 0)
		logged := captureLog(t)
		// 2 s, so the bound ends the held meaning statement and not the bm25 read before it
		// (endSearchStatementsAt says why).
		endSearchStatementsAt(t, w.served, 2*time.Second)
		release := holdMeaningStatements(t, w.database)
		mark, before := len(w.trace.recorded()), len(accessLines(t, logged))
		answer := searchBeforeTheBinaryDeadline(t, w.handler, aliceSearch(t.Context(), "/api/v1/search", "q="+hedgeQuery))
		release()
		requireSearchAnswered(t, answer, contracts.SearchDegradedMeaningTimeout, w.issue)
		events := w.trace.recorded()[mark:]
		meaningEnded, keywordStarted := statementTraceAt(events, meaning, true), statementTraceAt(events, keyword, false)
		if meaningEnded < 0 || keywordStarted < meaningEnded {
			t.Fatalf("the meaning statement ended at %d of the search's statements and the keyword statement started at %d, "+
				"want the keyword statement started only after the meaning statement ended: %+v", meaningEnded, keywordStarted, events)
		}
		if timeout, set := searchTimeoutBefore(events, keywordStarted); !set || timeout > searchTimeoutFallbackBudget {
			t.Errorf("the keyword statement ran under statement_timeout %s (set %t), want at most the %s of the fallback after the bound",
				timeout, set, searchTimeoutFallbackBudget)
		}
		if fallback := searchFallbackOn(t, logged, before); fallback != searchFallbackKeyword {
			t.Errorf("the request line names search_fallback=%q, want %q", fallback, searchFallbackKeyword)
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

// requireMeaningStatementAlone fails the test unless events, statements a hedge world's search
// recorded, start its meaning statement once and its keyword statement never; who names the
// search in the failure.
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
	// A search of one word with no kind and no filter ranks first (ranksFirstAtACut).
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
	if timeout, set := searchTimeoutBefore(events, keywordStarted); !set || timeout <= meaningShare || timeout > searchKeywordBudgetAtACut {
		t.Errorf("the keyword statement at the cut ran under statement_timeout %s (set %t), want the keyword share, at most %s",
			timeout, set, searchKeywordBudgetAtACut)
	}
}
