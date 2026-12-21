package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// namesBoundFixture is a server with one issue whose title holds sextant, and the parameters of a
// keystroke search for it with its query read, as runSearch hands them to readSearchBM25.
func namesBoundFixture(t *testing.T, project string) (*store.Store, *server, searchParameters) {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{})
	ctx := t.Context()
	createSuggestionProject(t, handler, project)
	createSearchIssue(t, handler, project, "Sextant calibration", "The sextant drifts by a degree.")
	refreshVocabulary(t, ctx, database)
	parameters := searchParameters{text: "sextant", limit: searchDefaultLimit, keywordsOnly: true,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	engine, err := readSearchEngine(ctx, database.Pool, parameters.text)
	if err != nil {
		t.Fatalf("read the query %q: %v", parameters.text, err)
	}
	parameters.engine = &engine
	return database, directServer(deps), parameters
}

// statementTimeoutMS is statement_timeout as q reads it now, in milliseconds.
func statementTimeoutMS(t *testing.T, q pgx.Tx) int64 {
	t.Helper()
	var ms int64
	if err := q.QueryRow(context.Background(),
		`select setting::bigint from pg_settings where name = 'statement_timeout'`).Scan(&ms); err != nil {
		t.Fatalf("read statement_timeout: %v", err)
	}
	return ms
}

// namesStatementWaits waits until the backend pid has waited on a lock for at least waited in the
// statement it runs.
func namesStatementWaits(t *testing.T, database *store.Store, pid uint32, waited time.Duration) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the names statement to wait on search_items for %s", waited), func() (string, bool) {
		var locked bool
		var ms float64
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(wait_event_type = 'Lock', false),
			       coalesce(extract(epoch from clock_timestamp() - query_start) * 1000, 0)
			  from pg_stat_activity where pid = $1`, int64(pid)).Scan(&locked, &ms); err != nil {
			t.Fatalf("read backend %d: %v", pid, err)
		}
		return fmt.Sprintf("backend %d waits on a lock: %t, for %.0f ms", pid, locked, ms), locked && ms >= float64(waited.Milliseconds())
	})
}

// The names statement and the bm25 read share one deadline (readSearchBM25): the transaction holds
// the names statement to the search's bound, and the names statement leaves the read
// statement_timeout set to what is left of that bound, so a slow names statement shortens the read
// rather than giving it a fresh bound. A names statement that waits half a second of a five-second
// bound on a lock of search_items leaves at most four and a half seconds.
//
// Control: the transaction reads the whole five seconds just before the names statement, so a names
// statement that left the setting alone fails the check.
func TestTheNamesStatementAndTheReadShareOneBound(t *testing.T) {
	t.Parallel()
	database, served, parameters := namesBoundFixture(t, "PFXD")
	ctx := t.Context()
	const bound, waited = 5 * time.Second, 500 * time.Millisecond
	tx, err := served.beginKeywordRead(ctx, parameters, bound)
	if err != nil {
		t.Fatalf("begin the keyword read: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if before := statementTimeoutMS(t, tx); before != bound.Milliseconds() {
		t.Fatalf("statement_timeout = %d ms before the names statement, want the search's bound, %d ms", before, bound.Milliseconds())
	}
	var pid uint32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the transaction's backend: %v", err)
	}
	release := holdLock(t, database, "lock table search_items in access exclusive mode")
	answered := make(chan error, 1)
	go func() {
		_, err := readSearchNames(ctx, tx, parameters, *parameters.engine, true, bound)
		answered <- err
	}()
	namesStatementWaits(t, database, pid, waited)
	release()
	if err := testwait.Receive(t, "the names statement to answer", answered); err != nil {
		t.Fatalf("the names statement: %v", err)
	}
	if after, most := statementTimeoutMS(t, tx), (bound - waited).Milliseconds(); after < 1 || after > most {
		t.Errorf("statement_timeout = %d ms after a names statement that waited %s of a %s bound, want 1 to %d ms: "+
			"the read after it is to run under what is left of the bound", after, waited, bound, most)
	}
}

// The read opens no subtransaction: once readSearchBM25 answers, its transaction exports its
// snapshot, which pg_export_snapshot refuses inside a subtransaction (SQLSTATE 25001), and which a
// read split across statements relies on. Where the bound ends the names statement, the search
// ends as a read the bound ends does: searchEndedAt carries the bound, and runSearch answers
// errSearchTimedOut, 503 SEARCH_TIMEOUT naming that bound. That statement aborts the transaction,
// which is left in no subtransaction: the export then fails with 25P02, never 25001.
//
// Control: the same read inside a pgx nested transaction, a SAVEPOINT the test leaves open, fails
// the export with 25001, so the check sees the fault it guards against.
func TestTheReadLeavesNoSubtransactionOpen(t *testing.T) {
	t.Parallel()
	database, served, parameters := namesBoundFixture(t, "PFXV")
	ctx := t.Context()
	export := func(q pgx.Tx) error {
		var snapshot string
		return q.QueryRow(ctx, `select pg_export_snapshot()`).Scan(&snapshot)
	}
	begin := func(bound time.Duration) pgx.Tx {
		tx, err := served.beginKeywordRead(ctx, parameters, bound)
		if err != nil {
			t.Fatalf("begin the keyword read: %v", err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
		return tx
	}

	tx := begin(searchStatementBound)
	if read, err := readSearchBM25(ctx, tx, parameters, searchStatementBound); err != nil || len(read.ids) == 0 {
		t.Fatalf("the read answered %d candidates, %v; want the sextant issue", len(read.ids), err)
	}
	if err := export(tx); err != nil {
		t.Errorf("pg_export_snapshot() after the read answered: %v; want the transaction's snapshot", err)
	}

	control := begin(searchStatementBound)
	nested, err := control.Begin(ctx)
	if err != nil {
		t.Fatalf("open the control's savepoint: %v", err)
	}
	if _, err := readSearchBM25(ctx, nested, parameters, searchStatementBound); err != nil {
		t.Fatalf("the control's read: %v", err)
	}
	if refused := store.ReadSQLState(export(nested)); !refused.Is(pgerrcode.ActiveSQLTransaction) {
		t.Fatalf("control: pg_export_snapshot() inside an open savepoint answered %v, want SQLSTATE %s", export(nested), pgerrcode.ActiveSQLTransaction)
	}

	// The two transactions above read search_items, so they end before the test takes the lock.
	for _, open := range []pgx.Tx{tx, control} {
		if err := open.Rollback(ctx); err != nil {
			t.Fatalf("roll back a finished read: %v", err)
		}
	}
	const short = 300 * time.Millisecond
	ended := begin(short)
	release := holdLock(t, database, "lock table search_items in access exclusive mode")
	defer release()
	_, err = readSearchBM25(ctx, ended, parameters, short)
	var statement *endedSearchStatement
	if !errors.As(err, &statement) || statement.bound != short || !errors.Is(searchFailed(ctx, err), errSearchTimedOut) {
		t.Fatalf("the read whose names statement waited past its %s bound answered %v; want the statement ended at that bound, "+
			"answered as a timed-out search", short, err)
	}
	switch refused := store.ReadSQLState(export(ended)); {
	case refused.Is(pgerrcode.ActiveSQLTransaction):
		t.Errorf("pg_export_snapshot() after the ended names statement failed with SQLSTATE 25001: the read left a subtransaction open")
	case !refused.Is(pgerrcode.InFailedSQLTransaction):
		t.Errorf("pg_export_snapshot() after the ended names statement answered %v, want SQLSTATE %s, the transaction the ended statement aborted",
			export(ended), pgerrcode.InFailedSQLTransaction)
	}
}

// A keystroke search whose names statement runs past the search's bound answers as a search whose
// read ran past it: 503 SEARCH_TIMEOUT, naming that bound. The bound is 2 s, which the same search
// answers well inside with nothing holding search_items (as the meaning bound tests set it,
// endSearchStatementsAt).
//
// Control: the same search with the lock released answers 200 under the same bound, so it is the
// names statement's wait, and not the bound alone, that ends the first one.
func TestANamesStatementPastTheBoundEndsTheSearchAsTheReadsTimeoutDoes(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXO")
	createSearchIssue(t, handler, "PFXO", "Sextant calibration", "The sextant drifts by a degree.")
	refreshVocabulary(t, ctx, database)
	served.deps.SearchItemsWorkerRuns = true
	const bound = 2 * time.Second
	endSearchStatementsAt(t, served, bound)
	release := holdLock(t, database, "lock table search_items in access exclusive mode")
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?q=sextant&keywords_only=true", nil, "alice")
	release()
	if body := response.Body.String(); response.Code != http.StatusServiceUnavailable ||
		!strings.Contains(body, `"SEARCH_TIMEOUT"`) || !strings.Contains(body, store.StatementTimeout(bound).String()+" bound") {
		t.Errorf("the search whose names statement waited past its %s bound answered %d %s; want 503 SEARCH_TIMEOUT naming %s",
			bound, response.Code, body, store.StatementTimeout(bound))
	}
	if again := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?q=sextant&keywords_only=true", nil, "alice"); again.Code != http.StatusOK {
		t.Errorf("control: the same search with the lock released answered %d %s, want 200", again.Code, again.Body.String())
	}
}
