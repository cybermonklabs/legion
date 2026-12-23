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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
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
// server rather than answered, without a test waiting production's fifteen seconds out, and the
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
// run, and the bound is what ends it. At the present, were the bound ever to end one of the
// `set local` statements it precedes instead, beginSearchScan would fail with that same
// cancellation, and each caller below reports it the same way. At a cut it would not: there
// every statement before the search's own runs under what is left of the search's one deadline,
// so a 57014 on one of them names the whole bound at a cut and starts no keyword fallback, where
// the statement's own names its share and may start one (searchEndedUnder, whose comment is the
// statement contract). So a test at a cut that reads which bound a 503 names ends the one
// statement it means (TestEachStatementOfASearchTransactionAnswersItsBound,
// TestSearchReportsAStatementAtACutTheServerEnded) under production's bounds, and one that
// shortens the meaning statement's share at a cut keeps the keyword budget in the deadline
// (splitSearchStatementsAtACut), seconds that every statement before the share's has to run in.
// A search of the present also runs its bm25 read (readBM25) under the same bound, and no hold
// holds that read; a bound that ends the read falls back the same way. So no test here depends on
// which statement the bound ends, except the two rows that read in the trace that the bound ended
// the meaning statement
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

// cutBoundsOf is a server on deps (directServer) whose whole bound at a cut is whole, of which a
// search at a cut keeps keyword for its keyword fallback (searchBoundsAtACut), as a server built
// with testServerOptions' cutStatementBound and searchCutKeywordBudget does. A meaning statement at
// a cut runs under the less of its share and what is left of the deadline, so a test that needs one
// of the two in force pins both bounds.
func cutBoundsOf(deps Deps, whole, keyword time.Duration) *server {
	pinned := directServer(deps)
	pinned.cutStatementBound, pinned.searchCutKeywordBudget = whole, keyword
	return pinned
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
// of that: a backend whose client closed its connection ends its statement within a second. The
// two index settings are read with them: all four reach a query the same way, and a list that
// lost one of them fails here. It holds for the transaction a meaning search opens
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

			var timeout, check, efSearch, iterativeScan string
			if err := tx.QueryRow(ctx, `select current_setting('statement_timeout'), current_setting('client_connection_check_interval'),
				current_setting('hnsw.ef_search'), current_setting('hnsw.iterative_scan')`).Scan(&timeout, &check, &efSearch, &iterativeScan); err != nil {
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
			if efSearch != "400" || iterativeScan != "relaxed_order" {
				t.Fatalf("hnsw.ef_search = %q and hnsw.iterative_scan = %q, want 400 and relaxed_order", efSearch, iterativeScan)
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
// transaction it opened back rather than handing the caller a half-set one or leaving the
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
// sent the statement. left records that it did.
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
// transaction a statement ran in is a fact of the backend it ran on. batch numbers the batch it
// was sent in, the first batch the recorder saw 1, and is 0 for a statement sent alone: a setting
// holds the statement after it to its bound only where both go in one pipeline, with no round
// trip between them.
type backendStatement struct {
	pid   uint32
	sql   string
	batch int
}

// backendStatements records every statement started on the pool it traces (storetest.Traced),
// in the order they started, each with its backend: a batch's one by one, in the order pgx reads
// their results, which is the order it sent them, each with its batch's number.
type backendStatements struct {
	mu      sync.Mutex
	seen    []backendStatement
	batches int
}

// backendBatchKey carries a batch's number from TraceBatchStart to its TraceBatchQuery calls,
// which pgx makes with the context TraceBatchStart answered.
type backendBatchKey struct{}

func (b *backendStatements) record(conn *pgx.Conn, sql string, batch int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seen = append(b.seen, backendStatement{pid: conn.PgConn().PID(), sql: sql, batch: batch})
}

func (b *backendStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	b.record(conn, data.SQL, 0)
	return ctx
}

func (b *backendStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (b *backendStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.batches++
	return context.WithValue(ctx, backendBatchKey{}, b.batches)
}

func (b *backendStatements) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	batch, _ := ctx.Value(backendBatchKey{}).(int)
	b.record(conn, data.SQL, batch)
}

func (b *backendStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// statements is a copy of what b has recorded so far.
func (b *backendStatements) statements() []backendStatement {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.seen)
}

// searchBoundSetting is the statement_timeout setting R1 holds the transaction of every search
// statement to: 15 s in the whole milliseconds store.StatementTimeoutSetting writes. The search
// statement tests hand it to unboundedBecause with searchClientConnectionCheck, the interval at
// which Postgres checks, while the statement runs, that its client is still connected: every
// search statement's transaction holds both.
var searchBoundSetting = store.StatementTimeoutSetting(15 * time.Second)

// unboundedBecause says why the statement at position at of seen did not run inside a
// transaction that, after its begin, ran setting and every one of more, and is empty when it did.
// setting is a parameter of its own so that every call names at least one: a call naming none
// would pass any statement that runs inside any transaction. A search statement's setting is its
// statement_timeout (searchBoundSetting, which at a cut is the whole bound its transaction's first
// setting holds), with searchClientConnectionCheck in more. It reads the statements its own
// backend ran before it, newest first: a commit, rollback, end or abort met before any begin is a
// statement run outside any transaction, and a begin met before the settings is a transaction
// that did not apply them. A rollback to a savepoint ends no transaction. The message for a
// transaction that did not apply them names the `set local` statements it did run between its
// begin and the statement, oldest first, so that a statement holding another bound shows itself.
//
// apart is how the code under test sent the settings. With apart false they must all be in one
// `set local` statement, separated by "; ", as beginSearchScan sends its settings at the present
// in one Exec. With apart true each may be in a statement of its own between the begin and the
// statement, as a search at a cut sends them, in its settings' pipeline (setSearchScanAtACut),
// where the store refuses a list of statements. With one setting the two are the same.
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

// leftMissingBefore says which statement of the transaction of seen[at], after the record of its
// deadline (searchDeadlineSetting(whole)), ran without its setting right before it on its
// backend, in one pipeline with it, and is empty where none did: seen[at] after last, the setting
// it runs under, and each statement before it after searchStatementLeft, since the share's setting
// before a statement of the setup or the progress read would hold it to that share, where it runs
// under what is left. A setting needs none before it - searchStatementLeft, and last, which
// queryWithin also runs alone before its pipeline - and the ROLLBACK TO that ends the progress
// read's savepoint goes alone (endEmbeddingProjectKeysFilledReadAtACut).
func leftMissingBefore(seen []backendStatement, at int, whole time.Duration, last string) string {
	var ran []backendStatement
	for earlier := at; earlier >= 0; earlier-- {
		if seen[earlier].pid != seen[at].pid {
			continue
		}
		if searchTransactionBegins(seen[earlier].sql) {
			break
		}
		ran = append(ran, seen[earlier])
	}
	slices.Reverse(ran)
	record := slices.IndexFunc(ran, func(statement backendStatement) bool { return statement.sql == searchDeadlineSetting(whole) })
	if record < 0 {
		return fmt.Sprintf("its transaction recorded no deadline %s past its begin (%q)", whole, searchDeadlineSetting(whole))
	}
	for index := record + 1; index < len(ran); index++ {
		statement, before, want := ran[index], ran[index-1], searchStatementLeft
		switch {
		case index == len(ran)-1:
			want = last
		case statement.sql == searchStatementLeft || statement.sql == last:
			continue
		case statement.sql == embeddingProjectKeysFilledUndo:
			if statement.batch != 0 {
				return fmt.Sprintf("its transaction ran %q in a pipeline, where it goes alone", statement.sql)
			}
			continue
		}
		if before.sql != want || before.batch == 0 || before.batch != statement.batch {
			return fmt.Sprintf("its transaction ran %.80q (batch %d) with %.80q (batch %d) right before it, want %.80q in one pipeline with it",
				statement.sql, statement.batch, before.sql, before.batch, want)
		}
	}
	return ""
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
// project_key fill is done; and meaning joined, for a filtered search.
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
// Each search is also held to the statement it names, the read and the count before it, and the
// number of times it runs each, and to the answer that says which shape it was (degraded), so a
// fixture that stopped reaching a shape fails rather than passing on statements it never ran.
func TestEverySearchStatementRunsInsideItsBoundedTransaction(t *testing.T) {
	t.Parallel()
	// The second word matches nothing; BM25 must find the first in one pass.
	const degradedQuery, anyWordQuery = "lighthouse keeper", "lighthouse zzzabsent"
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
				if why := unboundedBecause(seen, at, false, searchBoundSetting, searchClientConnectionCheck); why != "" {
					t.Errorf("%s, run %d of this search: %s", name, ran[name], why)
				} else {
					covered[name] = true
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

// boundLeftBetween says why the statement at position at of seen, a search of the present's capped
// count or page statement, was not bounded by what the bound had left after the statement before
// it at from, which from names, on the same backend, and is empty when it was: a `set local
// statement_timeout` between the two, below SearchStatementBound, and any later one between them
// no longer than the one before it. The count is held to what the bm25 read left (readBM25), and
// the page statement to what the count left (countBM25) and, where the search then waited for its
// query embedding, to what the wait left (runMeaningSearch), so the read, the count, the wait and
// the page statement together run within the one bound. from is -1 where no such statement ran
// before this one: every search of the present runs its read, then its count, before its page
// statement, which takes both answers as its arguments, so a statement with none before it is
// refused. Each setting is the bound less the time spent, in whole milliseconds
// (store.StatementTimeoutSetting), and the statement before took time, so it is at most the bound
// less 1 ms: a setting of the whole bound is a fresh bound, which leaves that time unpaid, and a
// later setting longer than the one before it gives back time already spent.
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
	// A reset and the remaining timeout are sent together, so examine each part of the message.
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

// boundLeftBetween refuses a statement that ran before the statement whose answer it takes, a
// bound written as the whole SearchStatementBound, which leaves the earlier statement's time
// unpaid, a bound set on another backend, a statement after the count with no bound of its own
// set after the count, and a bound after the wait for the embedding longer than the count's,
// and passes the bound readBM25 writes after a read of 1 ms, the bound countBM25 writes after the
// count, and the shorter one runMeaningSearch writes after a wait. Each row is the statements as
// TestEverySearchStatementRunsInsideItsBoundedTransaction records them, with the positions it
// passes: the earlier statement's, -1 where none came before the statement, and the statement's.
func TestBoundLeftBetweenRefusesAPageBeforeTheReadAndAFreshBound(t *testing.T) {
	t.Parallel()
	const read, count, page = "bm25 read", "capped count", "page statement"
	reset := searchBM25ReadPlanReset + "; "
	left := store.StatementTimeoutSetting(SearchStatementBound - time.Millisecond)
	countLeft := store.StatementTimeoutSetting(SearchStatementBound - 2*time.Millisecond)
	waitLeft := store.StatementTimeoutSetting(SearchStatementBound - 200*time.Millisecond)
	sent := func(pid uint32, sql string) backendStatement { return backendStatement{pid: pid, sql: sql} }
	cases := []struct {
		name       string
		seen       []backendStatement
		fromAt, at int
		from       string
		refuse     bool
	}{
		{"the bound the read left", []backendStatement{sent(1, read), sent(1, reset+left), sent(1, page)}, 0, 2, searchReadName, false},
		{"the page before the read", []backendStatement{sent(1, page), sent(1, read), sent(1, reset+left)}, -1, 0, searchReadName, true},
		{"a fresh whole bound", []backendStatement{sent(1, read), sent(1, reset+store.StatementTimeoutSetting(SearchStatementBound)), sent(1, page)}, 0, 2, searchReadName, true},
		{"the bound on another backend", []backendStatement{sent(1, read), sent(2, reset+left), sent(1, page)}, 0, 2, searchReadName, true},
		{"the bound the count left", []backendStatement{sent(1, read), sent(1, reset+left), sent(1, count), sent(1, countLeft), sent(1, page)}, 2, 4, searchCountName, false},
		{"no bound after the count", []backendStatement{sent(1, read), sent(1, reset+left), sent(1, count), sent(1, page)}, 2, 3, searchCountName, true},
		{"the bound the wait left", []backendStatement{sent(1, read), sent(1, reset+left), sent(1, count), sent(1, countLeft), sent(1, waitLeft), sent(1, page)}, 2, 5, searchCountName, false},
		{"a longer bound after the wait", []backendStatement{sent(1, read), sent(1, reset+left), sent(1, count), sent(1, waitLeft), sent(1, countLeft), sent(1, page)}, 2, 5, searchCountName, true},
	}
	for _, c := range cases {
		if why := boundLeftBetween(c.seen, c.fromAt, c.at, c.from); (why != "") != c.refuse {
			t.Errorf("%s: boundLeftBetween answered %q; want a refusal: %t", c.name, why, c.refuse)
		}
	}
}

// A search at a cut runs its statements in transactions beginKeywordRead and beginMeaningRead open,
// under one deadline and the same connection check as a search of the present. Each scan records
// its deadline, the server's whole bound at a cut past its begin on Postgres's clock
// (searchDeadlineSetting), and its last setting leaves statement_timeout at what is left of that
// deadline, at most the whole bound. The setting right before the keyword statement
// (searchStatementLeft) holds it to what is left, and the one right before the meaning statement
// (searchShareLeft) to the less of its share and what is left (searchBoundsAtACut). Which of those
// two is less depends on how long the transaction ran before the setting, so each meaning row pins
// it with bounds a server of its own takes: a whole bound past any run, of which the keyword budget
// leaves the meaning statement 9 s, keeps the share in force however long the begin took; and a
// keyword budget of 100 ms, which Postgres's clock in the transaction, the clock the setting reads
// what is left on, has run past twice over before the setting, leaves less than the share, so what
// is left is in force however fast the machine is. Where what is left is in force, the limit is at
// least what is left as the row reads it in the same query as the limit, since the setting read
// Postgres's clock before that read. At a cut the store refuses the list of statements
// beginSearchScan sends the settings in at the present (asof.Bind), so they go in one pipeline there
// (setSearchScanAtACut): a scan whose settings went in one Exec would fail to begin here. Each scan
// is begun on a context that carries a cut, and its settings are read inside it, the meaning scan's
// two index settings with them, and the server's own defaults on the pool after it: every setting
// is local to the transaction.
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
	const share, keywordBelowTheWait = 9 * time.Second, 100 * time.Millisecond
	for _, scan := range []struct {
		name string
		// whole and keyword are the server's whole bound and keyword budget at a cut, zero for
		// production's.
		whole, keyword time.Duration
		meaning        bool
		// wait is how far Postgres's clock in the transaction has run past its begin before the
		// statement's own setting runs.
		wait time.Duration
		// bound is the statement_timeout Postgres shows once that setting ran, empty where that is
		// what was left of the deadline, below the share for a meaning statement.
		bound string
	}{
		{name: "keyword"},
		{name: "meaning, under its share", whole: pastTheRun + share, keyword: pastTheRun, meaning: true, bound: "9s"},
		{name: "meaning, under what is left of the deadline", whole: pastTheRun, keyword: keywordBelowTheWait, meaning: true, wait: 2 * keywordBelowTheWait},
	} {
		t.Run(scan.name, func(t *testing.T) {
			served := cutBoundsOf(deps, scan.whole, scan.keyword)
			whole := served.cutBound()
			meaningShare, _ := served.searchBounds(atCut)
			begin, setting := served.beginKeywordRead, searchStatementLeft
			if scan.meaning {
				begin, setting = served.beginMeaningRead, searchShareLeft(meaningShare)
			}
			tx, err := begin(atCut, cutSearch, whole)
			if err != nil {
				t.Fatalf("begin the %s scan at a cut: %v", scan.name, err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			left := func(where string) (recorded, timeout, remaining float64) {
				t.Helper()
				if err := tx.QueryRow(context.Background(), `select current_setting('`+searchDeadlineParameter+`')::numeric - extract(epoch from transaction_timestamp()) * 1000,
					extract(epoch from current_setting('statement_timeout')::interval) * 1000,
					current_setting('`+searchDeadlineParameter+`')::numeric - extract(epoch from clock_timestamp()) * 1000`).Scan(&recorded, &timeout, &remaining); err != nil {
					t.Fatalf("read the %s scan's deadline, statement_timeout and what is left of the deadline %s: %v", scan.name, where, err)
				}
				return recorded, timeout, remaining
			}
			if recorded, timeout, _ := left("once it has begun"); recorded != float64(whole.Milliseconds()) || timeout <= 0 || timeout > recorded {
				t.Fatalf("the %s scan at a cut recorded its deadline %v ms past its begin, and left statement_timeout %v ms, "+
					"want the whole bound at a cut, %d ms, and what is left of it", scan.name, recorded, timeout, whole.Milliseconds())
			}
			if _, check := showSearchScanSettings(t, tx, "once the "+scan.name+" scan at a cut has begun"); check != "1s" {
				t.Fatalf("client_connection_check_interval = %q once the %s scan at a cut has begun, want 1s", check, scan.name)
			}
			if scan.wait > 0 {
				testwait.Until(t, fmt.Sprintf("Postgres's clock in the %s scan at a cut to run %s past its begin", scan.name, scan.wait), func() (float64, bool) {
					var ran float64
					if err := tx.QueryRow(context.Background(), `select extract(epoch from clock_timestamp() - transaction_timestamp()) * 1000`).Scan(&ran); err != nil {
						t.Fatalf("read how long the %s scan at a cut has run on Postgres's clock: %v", scan.name, err)
					}
					return ran, ran >= float64(scan.wait.Milliseconds())
				})
			}
			if _, err := tx.Exec(context.Background(), setting); err != nil {
				t.Fatalf("set the %s statement's bound at a cut: %v", scan.name, err)
			}
			timeout, _ := showSearchScanSettings(t, tx, "inside the "+scan.name+" scan at a cut")
			_, inForce, remaining := left("once its statement's bound is set")
			switch {
			case inForce <= 0 || inForce > float64(whole.Milliseconds()):
				t.Fatalf("statement_timeout = %q (%v ms) for the %s statement at a cut, want at most what is left of the %s deadline",
					timeout, inForce, scan.name, whole)
			case scan.bound != "" && timeout != scan.bound:
				t.Fatalf("statement_timeout = %q (%v ms) for the %s statement at a cut, want %s", timeout, inForce, scan.name, scan.bound)
			case scan.bound == "" && scan.meaning && inForce >= float64(meaningShare.Milliseconds()):
				t.Fatalf("statement_timeout = %q (%v ms) for the %s statement at a cut, want what was left of the deadline, below the %s share",
					timeout, inForce, scan.name, meaningShare)
			case scan.bound == "" && inForce < remaining:
				t.Fatalf("statement_timeout = %q (%v ms) for the %s statement at a cut, want what was left of the deadline at its setting, "+
					"at least the %v ms left of it at the read after that setting", timeout, inForce, scan.name, remaining)
			}
			if scan.meaning {
				var efSearch, iterativeScan string
				if err := tx.QueryRow(context.Background(), `select current_setting('hnsw.ef_search'), current_setting('hnsw.iterative_scan')`).
					Scan(&efSearch, &iterativeScan); err != nil {
					t.Fatalf("read the index settings of the meaning scan at a cut: %v", err)
				}
				if efSearch != "400" || iterativeScan != "relaxed_order" {
					t.Fatalf("hnsw.ef_search = %q and hnsw.iterative_scan = %q at a cut, want 400 and relaxed_order", efSearch, iterativeScan)
				}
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
// 503 SEARCH_TIMEOUT, naming the bound of the statement that ran out, and no result. Each row ends
// the one statement it holds. The search runs while a table its statement reads is held:
// message_blocks for the keyword statement at a cut, whose page read names it
// (searchPageAndTailReading) as the present one's does (holdKeywordStatements), and embeddings for
// the meaning one (holdMeaningStatements). Nothing a search at a cut runs before its statement
// reads either: the reach of the keyword table (store.TextVersionsAt), the key lookup, the numnode
// check and the fill's progress read. Once the statement's backend is queued behind that lock, the
// row cancels it (pg_cancel_backend), so Postgres ends that statement and no other
// (cancelOnceQueued).
//
// A keyword statement at a cut runs under what is left of the search's one deadline, so its 503
// names the whole bound at a cut. A meaning statement runs under the less of its share and what is
// left of that deadline, and which is less depends on how long the search ran before it, so the
// server's whole bound is past any run and its keyword budget leaves the meaning statement a 9 s
// share: the share is in force however slow the setup. Its 57014 names that share and starts the
// fallback, which finds no hit for a word only the issue's vector answers, so the 503 names the
// meaning statement's 9 s. It holds on each path that runs one of them - keywords only, keywords
// because no embedder answered, and meaning - for the statement built for a search that ranks
// first and for the one built for a search that reads whole (a search narrowed by its author), for
// a search naming the issue's kind, and for a meaning search naming the issue's project, which
// reads the fill's progress first. Each search is first answered at the cut on this server, so the
// 503 after it is the statement the row ended and not a broken fixture.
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
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		embedder: embedder, cutStatementBound: pastTheRun + 9*time.Second, searchCutKeywordBudget: pastTheRun,
	})
	issue := createInteractionIssue(t, handler, "CUTBOUND", title, spec)
	processAllPending(t, database, embedder)
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	fillTextVersionsPast(t, database, cut)
	share, _ := served.searchBounds(asof.WithCut(context.Background(), cut))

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
				t.Fatalf("search at the cut with nothing held: status=%d %s=%q body=%s, want 200 at the cut %s",
					healthy.Code, contracts.DispatchAsOfHeader, healthy.Header().Get(contracts.DispatchAsOfHeader), healthy.Body.String(), cut)
			}
			answer := decodeBody[displaymodel.SearchResponse](t, healthy)
			if (answer.Degraded != "") != search.degraded || len(answer.Results) != 1 || answer.Results[0].ID != issue.Key {
				t.Fatalf("search at the cut with nothing held = %+v, want the issue %s, degraded %v",
					answer, issue.Key, search.degraded)
			}

			lock, bound := "lock table message_blocks in access exclusive mode", served.cutBound()
			if search.meaning {
				lock, bound = "lock table embeddings in access exclusive mode", share
			}
			ended := cancelOnceQueued(t, database, lock, func() *httptest.ResponseRecorder {
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, aliceSearch(context.Background(), search.path, query))
				return recorder
			})
			requireSearchTimedOut(t, ended, bound, issue.Key)
		})
	}
}

// A search at a cut whose meaning statement the server ends answers its keyword hits at the cut,
// marked meaning_timeout, within its bound. The meaning statement at a cut runs under its share
// of the bound and leaves the keyword statement at the cut the rest (searchBoundsAtACut).
//
// The meaning statement's bound here is 100 ms, beside a keyword budget past any run
// (splitSearchStatementsAtACut), so the share is in force however long the search's setup took,
// and the search runs while embeddings is held (holdMeaningStatements), so its meaning statement
// cannot answer before its 100 ms end it. The request's context ends at the server's bound, as a
// caller that waits the bound and no longer.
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

	splitSearchStatementsAtACut(t, w.served, 100*time.Millisecond, pastTheRun)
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

// keywordFallbackAtACutHeld is how long
// TestASearchAtACutGivesItsKeywordFallbackTheSecondsOneSecondCutsOff holds the keyword fallback at
// a cut before its BEGIN, on the server's clock, in the row whose fallback answers: 3 s, about what
// the keyword statement at a cut took on production (2.9 s, searchKeywordBudgetAtACut), past the
// 1 s a search of the present gives its fallback (searchTimeoutFallbackBudget) and inside the 6 s a
// search at a cut gives it.
const keywordFallbackAtACutHeld = 3 * time.Second

// searchBeginAtACut is the BEGIN of every search transaction at a cut: store.Pool opens each
// transaction under a cut read-only, and pgx writes its begin from those options.
const searchBeginAtACut = "begin read only"

// A search at a cut gives the keyword statement its meaning timeout falls back to production's
// keyword budget at a cut (searchKeywordBudgetAtACut), on both of the fallback's deadlines: the Go
// deadline the server arms on its own clock before the pool's acquire (searchDeadline), and the
// deadline its transaction records for Postgres (searchDeadlineSetting), which counts from that
// transaction's BEGIN. How long the machine takes before any BEGIN does not count: the server's
// clock is a fake that stands still until the test moves it, and Postgres's deadlines count from
// the BEGINs. The server's whole bound at a cut is past any run, and production's budget bounds two
// spans on Postgres's clock, which no hold reaches. One is the meaning transaction's own setup,
// from its BEGIN to the meaning statement's setting: the statement runs under the less of its
// share, the whole bound less the budget, and what is left of the deadline, and a setup longer
// than the budget leaves it under the deadline, whose end leaves no time for a fallback
// (searchLeftOf), as in production. The other is the fallback's own, from its BEGIN to the end of
// its keyword statement. With embeddings held (holdMeaningStatements) the test cancels the meaning
// statement once Postgres shows it waiting, which starts the fallback; a search that answers with
// no fallback fails the test at once with its answer. The test holds the fallback before its BEGIN
// (statementTrace.holdStart), moves the clock on, and lets it go: that wait counts against the
// fallback's Go deadline, armed before it, and not against Postgres's, which starts at the BEGIN
// after it.
//
// In the first row the test moves the clock keywordFallbackAtACutHeld on, and the search answers
// 200 marked meaning_timeout with its hit. No lock holds the keyword statement, so the row reads
// the limit the statement ran under rather than waiting it out: its run, past the store's prepare
// of it (statementRunAt), comes right after searchStatementLeft in its pipeline, whose limit is
// what is left of the deadline its transaction recorded, and that record must be production's
// budget and at least the hold (searchTimeoutBefore). In the second the test moves the clock to the
// fallback's Go deadline, which ends the fallback before pgx sends its BEGIN, and the search
// answers the 503 SEARCH_TIMEOUT that names the meaning statement's limit, its share, as the
// route's description says. searchFallbackBound's own rows
// (TestTheFallbackTakesWhatIsLeftOfTheDeadline) hold the bound a budget gives the fallback.
func TestASearchAtACutGivesItsKeywordFallbackTheSecondsOneSecondCutsOff(t *testing.T) {
	t.Parallel()
	production := searchKeywordBudgetAtACut
	if keywordFallbackAtACutHeld <= searchTimeoutFallbackBudget || keywordFallbackAtACutHeld >= production {
		t.Fatalf("the keyword fallback is held %s, want longer than the present's %s budget and shorter than a cut's %s",
			keywordFallbackAtACutHeld, searchTimeoutFallbackBudget, production)
	}
	trace := &statementTrace{}
	fake := clocktest.New(time.Now())
	w := newSearchAtCutWorldWith(t, testServerOptions{
		tracer: trace, clock: fake, cutStatementBound: 2 * pastTheRun,
	}, "CUTSLOW", "Tend the herb garden", "The gardener's notes.")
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
	mark := len(trace.recorded())
	if keywordsOnly := w.searchAt(t, keywords("marigold"), cut); keywordsOnly.hit("comment", comment) == nil {
		t.Fatalf("the keywords-only search at the cut misses the comment %s: %+v", comment, keywordsOnly.Results)
	}
	if statementRunAt(trace.recorded()[mark:], keywordAtTheCut) < 0 {
		t.Fatalf("the keywords-only search at the cut ran no statement of the text the fallback runs")
	}
	if healthy := w.searchAt(t, meaning("marigold"), cut); healthy.Degraded != "" || healthy.hit("comment", comment) == nil {
		t.Fatalf("the search at the cut while nothing is held = %+v (degraded %q), want the comment %s unmarked",
			healthy.Results, healthy.Degraded, comment)
	}
	share, budget := w.served.searchBoundsAtACut()
	if budget != production {
		t.Fatalf("the server gives the keyword fallback at a cut %s, want production's %s", budget, production)
	}

	for _, row := range []struct {
		name    string
		held    time.Duration
		answers bool
	}{
		{"a hold inside the fallback's deadline", keywordFallbackAtACutHeld, true},
		{"a hold to the fallback's deadline", budget + 2*searchTransactionMargin, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			releaseMeaning := holdMeaningStatements(t, w.database)
			mark := len(trace.recorded())
			answered := serveRequest(t, w.handler, http.MethodGet, "/api/v1/search/results?q=marigold&"+url.Values{asOfParameter: {cut.String()}}.Encode(), nil, "alice")
			pid, early := statementWaitsOrSearchAnswers(t, w.database, trace, mark, meaningAtTheCut, answered)
			if early != nil {
				t.Fatalf("the search at the cut answered before its meaning statement waited on embeddings: status=%d body=%s", early.Code, early.Body.String())
			}
			begin := trace.holdStart(t, searchBeginAtACut)
			if _, err := w.database.Pool.Exec(context.Background(), "select pg_cancel_backend($1)", int64(pid)); err != nil {
				t.Fatalf("cancel the meaning statement's backend %d: %v", pid, err)
			}
			awaitReadHeld(t, begin.reached(), answered, "the keyword fallback to be held at its BEGIN")
			fake.Advance(row.held)
			begin.release()
			answer := testwait.Receive(t, "the search at the cut to answer", answered)
			releaseMeaning()
			if !row.answers {
				requireSearchTimedOut(t, answer, share, comment)
				return
			}

			events := trace.recorded()[mark:]
			keywordRan := statementRunAt(events, keywordAtTheCut)
			if keywordRan >= 0 {
				if limit, set := searchTimeoutBefore(events, keywordRan); !set || limit != budget || limit < row.held {
					t.Fatalf("the keyword fallback's statement ran under a statement_timeout read as %s (read %t), want production's %s budget, at least the %s it was held",
						limit, set, budget, row.held)
				}
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("the search at the cut whose keyword fallback was held %s: status=%d body=%s, want 200",
					row.held, answer.Code, answer.Body.String())
			}
			at := searchAnswer{SearchResponse: decodeBody[displaymodel.SearchResponse](t, answer)}
			if at.Degraded != contracts.SearchDegradedMeaningTimeout || at.hit("comment", comment) == nil {
				t.Fatalf("the search at the cut whose keyword fallback was held %s = %+v (degraded %q), want the comment %s marked %q",
					row.held, at.Results, at.Degraded, comment, contracts.SearchDegradedMeaningTimeout)
			}
			if keywordRan < 0 {
				t.Fatalf("the search at the cut answered 200 but its keyword fallback ran no statement whose limit this test read")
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
// runs inside a transaction that, after its begin, ran the whole bound at a cut (15 s) as its first
// setting, recorded its deadline that bound past its begin (searchDeadlineSetting), and ran the 1 s
// check that the client is still connected; in which every statement after that record, the
// settings and the progress read's statements among them, ran right after a setting of what is
// left of the deadline, in one pipeline with it, but the ROLLBACK TO that ends the read's
// savepoint, which goes alone; and whose own statement ran right after the setting that holds it
// to its bound, in one pipeline with it (leftMissingBefore): searchShareLeft at the meaning
// statement's share, and searchStatementLeft for a keyword statement, whose bound is the deadline
// itself. At a cut the settings go in a statement each in one pipeline (setSearchScanAtACut), so
// they are read across the statements after the begin (unboundedBecause, apart). The store binds
// each statement at a cut to the cut (asof.Bind), so the text the tracer records is the bound one,
// which this test makes the same way. The embeddings project_key fill
// is recorded done, so a meaning search at the cut naming the project runs the scoped statement
// (meaningStatementAtACut).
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
	whole := served.cutBound()
	meaningShare, _ := served.searchBounds(asof.WithCut(context.Background(), cut))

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
	// texts names each text by the first reading that builds it and holds it to the setting that
	// must run right before it.
	texts := map[string]struct{ name, left string }{}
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
			left := searchStatementLeft
			if of.meaning && set|searchMeaningUnindexedKinds != searchNoKind {
				left = searchShareLeft(meaningShare)
			}
			texts[text] = struct{ name, left string }{fmt.Sprintf("set %d %s", set, of.name), left}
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
				if why := unboundedBecause(seen, at, true, searchBoundSetting, searchClientConnectionCheck); why != "" {
					t.Errorf("%s, run %d of this search: %s", name, ran[name], why)
				} else if why := leftMissingBefore(seen, at, whole, text.left); why != "" {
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
// ran on (conn.PgConn().PID()), its text, whether it was the store's prepare of that text by name
// rather than a run of it, and at its end the error it ended with.
type statementTraceEvent struct {
	ended   bool
	prepare bool
	pid     uint32
	sql     string
	err     error
}

// String is the event as a failure prints it: its text cut to its first 60 characters, since a
// search statement runs to kilobytes.
func (e statementTraceEvent) String() string {
	what, text := "start", strings.Join(strings.Fields(e.sql), " ")
	if e.ended {
		what = "end"
	}
	if e.prepare {
		what += " of the prepare"
	}
	if len(text) > 60 {
		text = text[:60] + "…"
	}
	if e.err != nil {
		return fmt.Sprintf("%s on %d of %q: %v", what, e.pid, text, e.err)
	}
	return fmt.Sprintf("%s on %d of %q", what, e.pid, text)
}

// statementTraceKey carries a statement's start from TraceQueryStart to its TraceQueryEnd, which pgx
// calls with the context TraceQueryStart answered.
type statementTraceKey struct{}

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
// ended on the pool it traces (testServerOptions.tracer): a query, a batch's statement, and a
// statement the store prepares by name before a pipeline at a cut (store.Pipeline), marked as a
// prepare (statementTraceEvent.prepare), where the statement's description waits on any lock a
// table of it is held in. It can hold, on the goroutine that runs it, each query or prepared
// statement of a text the test names at its start, before pgx sends it (holdStart), and the
// rollback that ends the transaction a statement of a named text ran in, once Postgres has rolled
// that transaction back and before its caller hears so (holdRollbackAfter): the caller then waits
// for its statement's answer as it would for a slow statement, while Postgres holds no lock or
// backend of it. A held start is recorded once it goes on, so the starts are recorded in the order
// Postgres received them. pgx traces a batch's statement only once its result has come back, so
// each is recorded then, its start and its end together, in the order the batch sent them.
type statementTrace struct {
	mu         sync.Mutex
	events     []statementTraceEvent
	starts     map[string]*statementTraceHold
	rollbacks  map[string]*statementTraceHold
	rollbackOf map[uint32]*statementTraceHold
}

func (s *statementTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	prepare, _ := ctx.Value(statementTracePrepareKey{}).(bool)
	started := statementTraceEvent{prepare: prepare, pid: conn.PgConn().PID(), sql: data.SQL}
	s.mu.Lock()
	hold := s.starts[data.SQL]
	if rollback := s.rollbacks[data.SQL]; rollback != nil {
		s.rollbackOf[started.pid] = rollback
	}
	s.mu.Unlock()
	if hold != nil {
		hold.wait()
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
		hold.wait()
	}
	s.mu.Lock()
	s.events = append(s.events, statementTraceEvent{ended: true, prepare: started.prepare, pid: started.pid, sql: started.sql, err: data.Err})
	s.mu.Unlock()
}

func (s *statementTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (s *statementTrace) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	pid := conn.PgConn().PID()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, statementTraceEvent{pid: pid, sql: data.SQL}, statementTraceEvent{ended: true, pid: pid, sql: data.SQL, err: data.Err})
}

func (s *statementTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// statementTracePrepareKey marks the context of a prepare statementTrace records, from its
// TracePrepareStart, through the TraceQueryStart that records its start as a prepare's, to its
// TracePrepareEnd.
type statementTracePrepareKey struct{}

// TracePrepareStart records a statement prepared by name as a statement of its own. A prepare pgx
// makes inside a query is that query's description, and the query records it.
func (s *statementTrace) TracePrepareStart(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	if _, inQuery := ctx.Value(statementTraceKey{}).(statementTraceEvent); inQuery {
		return ctx
	}
	return s.TraceQueryStart(context.WithValue(ctx, statementTracePrepareKey{}, true), conn, pgx.TraceQueryStartData{SQL: data.SQL})
}

func (s *statementTrace) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	if prepared, _ := ctx.Value(statementTracePrepareKey{}).(bool); prepared {
		s.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{Err: data.Err})
	}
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

// statementRunAt is the position in events of the first start of a run of a statement of text sql,
// past the store's prepare of that text (statementTraceEvent.prepare), and -1 where there is none.
// A statement at a cut runs in a pipeline after that prepare, right after its own setting of what
// is left of its deadline (queryWithin); the prepare runs under the lone setting before it.
func statementRunAt(events []statementTraceEvent, sql string) int {
	return slices.IndexFunc(events, func(event statementTraceEvent) bool {
		return event.sql == sql && !event.ended && !event.prepare
	})
}

// searchTimeoutBefore is the statement_timeout the statement whose start is at position at of
// events ran under, as the settings its own backend started before it, back to its transaction's
// begin, set it; the newest setting of statement_timeout decides. store.StatementTimeoutSetting
// sets its milliseconds: first of the list beginSearchScan sends after each begin at the present,
// and first of the settings at a cut. At a cut searchStatementLeft sets what is left of the
// deadline the transaction recorded (searchDeadlineSetting), and searchShareLeft the less of its
// share and that: such a setting reads as the bound of the newest record before it, held to its
// share, which is the statement's limit plus what Postgres's clock ran from the begin to the
// setting. False where the transaction set none, where its newest setting is of a text this read
// does not know, which it does not pass over for an older one, or where no record comes before a
// setting of what is left: the walk stops at the begin, as unboundedBecause's does, so a
// transaction that set no bound does not read the bound an earlier transaction on the same backend
// set.
func searchTimeoutBefore(events []statementTraceEvent, at int) (time.Duration, bool) {
	const setting = "set local statement_timeout = "
	var left bool
	var share time.Duration
	for earlier := at - 1; earlier >= 0; earlier-- {
		event := events[earlier]
		if event.ended || event.pid != events[at].pid {
			continue
		}
		if searchTransactionBegins(event.sql) {
			return 0, false
		}
		if left {
			recorded, isRecord := renderedValue(searchDeadlineSetting, event.sql)
			if !isRecord {
				continue
			}
			if share > 0 {
				recorded = min(recorded, share)
			}
			return recorded, true
		}
		if held, isShare := renderedValue(searchShareLeft, event.sql); isShare {
			left, share = true, held
			continue
		}
		if event.sql == searchStatementLeft {
			left = true
			continue
		}
		if !strings.Contains(event.sql, "statement_timeout") {
			continue
		}
		milliseconds, set := strings.CutPrefix(event.sql, setting)
		if !set {
			return 0, false
		}
		milliseconds, _, _ = strings.Cut(milliseconds, ";")
		value, err := strconv.ParseInt(milliseconds, 10, 64)
		return time.Duration(value) * time.Millisecond, err == nil
	}
	return 0, false
}

// renderedValue reads back the whole milliseconds render, a statement built around a duration,
// wrote into sql: the run of digits after the text render writes before 1 ms and before 2 ms
// alike, where rendering those milliseconds gives sql again whole.
func renderedValue(render func(time.Duration) string, sql string) (time.Duration, bool) {
	one, two := render(time.Millisecond), render(2*time.Millisecond)
	common := 0
	for common < len(one) && common < len(two) && one[common] == two[common] {
		common++
	}
	digits, found := strings.CutPrefix(sql, one[:common])
	end := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' })
	if !found || end <= 0 {
		return 0, false
	}
	milliseconds, err := strconv.ParseInt(digits[:end], 10, 64)
	value := time.Duration(milliseconds) * time.Millisecond
	return value, err == nil && render(value) == sql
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
// that share has ended it, its keyword statement at the cut runs after it, under the keyword
// budget, and answers its hits marked meaning_timeout. The hedge is 1 ms and the meaning share
// 100 ms, so a search at a cut that hedged would start its keyword statement while its meaning
// statement still ran, which the order of the statements read here fails. The limit is read from
// the settings before the keyword statement's run, past the store's prepare of it (statementRunAt),
// as searchTimeoutBefore reads them: the bound of the deadline the keyword transaction recorded,
// which is more than the run's own statement_timeout by what Postgres's clock ran from the begin to
// the setting. The keyword budget is past any run, so the share is in force however long the
// search's setup took.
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
	splitSearchStatementsAtACut(t, w.served, meaningShare, pastTheRun)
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
	if timeout, set := searchTimeoutBefore(events, statementRunAt(events, keywordAtTheCut)); !set || timeout <= meaningShare || timeout > pastTheRun {
		t.Errorf("the keyword statement at the cut ran under a statement_timeout read as %s (read %t), want more than the %s share and at most the keyword budget, %s",
			timeout, set, meaningShare, pastTheRun)
	}
}
