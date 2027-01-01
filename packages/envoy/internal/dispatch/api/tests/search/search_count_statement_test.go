//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func presentPageStatement(parameters searchkit.SearchParametersForTest, meaning bool) string {
	statements := searchkit.SearchParametersStatementsForTest(parameters)
	several, until := searchkit.SearchParametersProjectScopeForTest(parameters) == searchkit.SearchSeveralProjectsForTest, (*searchkit.SearchParametersUntilForTest(&parameters)) != nil
	if !meaning {
		switch {
		case several && until:
			return searchkit.SearchStatementsKeywordSeveralUntilForTest(statements)
		case several:
			return searchkit.SearchStatementsKeywordSeveralForTest(statements)
		case until:
			return searchkit.SearchStatementsKeywordUntilForTest(statements)
		}
		return searchkit.SearchStatementsKeywordForTest(statements)
	}
	switch {
	case several && until:
		return searchkit.SearchStatementsMeaningSeveralJoinedUntilForTest(statements)
	case until:
		return searchkit.SearchStatementsMeaningJoinedUntilForTest(statements)
	case several:
		statement, _ := searchkit.MeaningStatementForSeveralForTest(searchkit.SearchStatementsSearchMeaningFormsForTest(statements), searchkit.SearchParametersFilteredForTest(parameters))
		return statement
	}
	statement, _ := searchkit.MeaningStatementForForTest(searchkit.SearchStatementsSearchMeaningFormsForTest(statements), (*searchkit.SearchParametersProjectForTest(&parameters)), searchkit.SearchParametersFilteredForTest(parameters))
	return statement
}

func presentPageArguments(ctx context.Context, parameters searchkit.SearchParametersForTest, meaning bool) []any {
	if meaning {
		return searchkit.SearchMeaningQueryArgumentsForTest(ctx, parameters, apitest.QueryVector(), "count-statement-test")
	}
	return searchkit.SearchQueryArgumentsForTest(ctx, parameters)
}

type pageStatementWrite struct {
	mu    sync.Mutex
	page  string
	write func()
}

func (h *pageStatementWrite) Arm(page string, write func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.page, h.write = page, write
}

func (h *pageStatementWrite) armed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.write != nil
}

type pageStatementWriteKey struct{}

func (h *pageStatementWrite) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.mu.Lock()
	defer h.mu.Unlock()
	return context.WithValue(ctx, pageStatementWriteKey{}, h.write != nil && data.SQL == h.page)
}

func (h *pageStatementWrite) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if page, _ := ctx.Value(pageStatementWriteKey{}).(bool); !page {
		return
	}
	h.mu.Lock()
	write := h.write
	h.write = nil
	h.mu.Unlock()
	if write != nil {
		write()
	}
}

func searchResultIDs(response displaymodel.SearchResponse) []string {
	ids := make([]string, len(response.Results))
	for index, result := range response.Results {
		ids[index] = result.Kind + "/" + result.ID
	}
	return ids
}

// A search of the present reads its page statement and its capped count in one snapshot: its
// transaction is REPEATABLE READ (beginSearchScan), so a write committed in another connection
// after the page statement and before the count changes neither the page nor the total, which both
// answer the snapshot's search, the one answered before the write. The write hides one of SCOPE's
// comments, a hit of the search, as the page statement ends (pageStatementWrite). The steps
// readBM25, the page statement and countBM25, in this order, run once more in a transaction of the
// test's own under REPEATABLE READ, which must agree, and under READ COMMITTED, the control, where
// the count sees the write and the page did not: the page and its reach hold the hidden comment and
// the total does not count it. Each run hides another comment, and a search after it no longer finds
// that comment, so each write committed.
func TestAWriteBetweenTheCountAndThePageChangesNeither(t *testing.T) {
	t.Parallel()
	hook := &pageStatementWrite{}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: hook})
	scope := apitest.CreateInteractionIssue(t, handler, "SCOPE", "Orrery calibration", "The orrery drifts by a degree.")
	testserver.CreateProjectIssue(t, handler, "SCOPE", "Orrery gear train", "The orrery's gears need oiling.")
	comments := make([]string, 3)
	for index := range comments {
		comments[index] = apitest.SearchComment(t, handler, scope.Key, "alice", "The orrery case is cracked, note "+string(rune('a'+index))+".")
	}
	testserver.AwaitBackgroundWrites(t, served)
	ctx := context.Background()
	apitest.DrainSearchItems(t, ctx, database)
	runner := testserver.DirectServer(deps)
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Project: "SCOPE", Limit: searchkit.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	page := searchkit.SearchStatementsKeywordForTest(searchkit.SearchParametersStatementsForTest(parameters))
	search := func(t *testing.T) displaymodel.SearchResponse {
		t.Helper()
		response, err := api.ServerRunKeywordSearchForTest(runner, core.WithHeldViewerForTest(ctx, apitest.EveryProjectViewer), parameters, searchkit.SearchStatementBoundForTest)
		if err != nil {
			t.Fatalf("run the search: %v", err)
		}
		return response.SearchResponse
	}
	steps := func(level pgx.TxIsoLevel) func(*testing.T) displaymodel.SearchResponse {
		return func(t *testing.T) displaymodel.SearchResponse {
			t.Helper()
			tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: level})
			if err != nil {
				t.Fatalf("begin the transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := tx.Exec(ctx, strings.Join(searchkit.SearchScanSettingsForTest(searchkit.SearchParametersReadScanForTest(parameters, (*searchkit.SearchKeywordScanForTest)), searchkit.SearchStatementBoundForTest), "; ")); err != nil {
				t.Fatalf("set the search's settings: %v", err)
			}
			read, err := searchkit.ReadBM25ForTest(ctx, tx, parameters, searchkit.SearchStatementBoundForTest)
			if err != nil {
				t.Fatalf("run the bm25 read: %v", err)
			}
			uncounted := read
			*searchkit.SearchBM25ReadMatchedForTest(&uncounted) = new(int64)
			rows, err := tx.Query(ctx, page, searchkit.SearchBM25StatementArgumentsForTest(searchkit.SearchQueryArgumentsForTest(ctx, parameters), uncounted, true)...)
			if err != nil {
				t.Fatalf("run the page statement: %v", err)
			}
			response, err := searchkit.ScanSearchRowsForTest(rows, (*searchkit.SearchParametersTextForTest(&parameters)), (*searchkit.SearchParametersLimitForTest(&parameters)), (*searchkit.SearchParametersOffsetForTest(&parameters)), false)
			if err != nil {
				t.Fatalf("read the page statement: %v", err)
			}
			if read, err = searchkit.CountBM25ForTest(ctx, tx, parameters, read); err != nil {
				t.Fatalf("run the capped count: %v", err)
			}
			response.Total += int(**searchkit.SearchBM25ReadMatchedForTest(&read))
			return response
		}
	}
	for index, run := range []struct {
		name   string
		search func(*testing.T) displaymodel.SearchResponse
		agrees bool
	}{
		{"the search's own transaction", search, true},
		{"its steps under REPEATABLE READ", steps(pgx.RepeatableRead), true},
		{"control: its steps under READ COMMITTED", steps(pgx.ReadCommitted), false},
	} {
		t.Run(run.name, func(t *testing.T) {
			hidden := "comment/" + comments[index]
			snapshot := search(t)
			if !slices.Contains(searchResultIDs(snapshot), hidden) || snapshot.Total != snapshot.Reachable {
				t.Fatalf("before the write the search answers total %d, reach %d, %v: want %s among its hits and every hit counted",
					snapshot.Total, snapshot.Reachable, searchResultIDs(snapshot), hidden)
			}
			var written error
			hook.Arm(page, func() {
				_, written = database.Pool.Exec(context.Background(), `update comments set deleted_at = now() where id = $1`, comments[index])
			})
			got := run.search(t)
			if hook.armed() {
				t.Fatal("the page statement never ended, so the write never ran")
			}
			if written != nil {
				t.Fatalf("hide %s: %v", hidden, written)
			}
			if after := search(t); slices.Contains(searchResultIDs(after), hidden) {
				t.Fatalf("a search after the write still finds %s: the write did not commit", hidden)
			}
			same := got.Total == snapshot.Total && got.Reachable == snapshot.Reachable &&
				slices.Equal(searchResultIDs(got), searchResultIDs(snapshot))
			if run.agrees && !same {
				t.Errorf("with %s hidden as the page statement ends the search answers total %d, reach %d, %v; want the snapshot's total %d, reach %d, %v",
					hidden, got.Total, got.Reachable, searchResultIDs(got), snapshot.Total, snapshot.Reachable, searchResultIDs(snapshot))
			}
			if !run.agrees && (got.Total != snapshot.Total-1 || got.Reachable != snapshot.Reachable || !slices.Contains(searchResultIDs(got), hidden)) {
				t.Errorf("under READ COMMITTED the search answers total %d, reach %d, %v; want the count's total %d beside a page and reach of %d with %s",
					got.Total, got.Reachable, searchResultIDs(got), snapshot.Total-1, snapshot.Reachable, hidden)
			}
		})
	}
}

// Every transaction a search opens, keyword or meaning, at the present or at a cut, and a
// related-item check's, is a store Snapshot (beginSearchScan): it is REPEATABLE READ and read only, and its
// statements share one snapshot. A lock, and a write that its text shows, are refused before they are sent,
// and Postgres refuses a write that its text does not show (SQLSTATE 25006). The control is a transaction the
// pool opens with no options, which the same reads must see as READ COMMITTED and writable.
// If this test fails because it is brittle, delete it.
func TestASearchOfThePresentReadsOneReadOnlySnapshot(t *testing.T) {
	t.Parallel()
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	served := testserver.DirectServer(deps)
	oneProject := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Project: "ORRERY", Limit: searchkit.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer})
	cut := apitest.DatabaseCut(t, database)
	atCut := oneProject
	(*searchkit.SearchParametersVersionsForTest(&atCut)) = &store.TextVersions{Cut: cut.Time()}
	for _, scan := range []struct {
		name      string
		begin     func() (pgx.Tx, error)
		isolation string
		readOnly  string
	}{
		{"keyword search of the present", func() (pgx.Tx, error) {
			return api.ServerBeginKeywordReadForTest(served, ctx, oneProject, searchkit.SearchStatementBoundForTest)
		}, "repeatable read", "on"},
		{"meaning search of the present", func() (pgx.Tx, error) {
			return api.ServerBeginMeaningReadForTest(served, ctx, oneProject, searchkit.SearchStatementBoundForTest)
		}, "repeatable read", "on"},
		{"related-item check", func() (pgx.Tx, error) { return api.ServerBeginMeaningScanForTest(served, ctx) }, "repeatable read", "on"},
		{"keyword search at a cut", func() (pgx.Tx, error) {
			return api.ServerBeginKeywordReadForTest(served, asof.WithCut(ctx, cut), atCut, searchkit.SearchStatementBoundForTest)
		}, "repeatable read", "on"},
		{"meaning search at a cut", func() (pgx.Tx, error) {
			return api.ServerBeginMeaningReadForTest(served, asof.WithCut(ctx, cut), atCut, searchkit.SearchStatementBoundForTest)
		}, "repeatable read", "on"},
		{"control: a transaction with no options", func() (pgx.Tx, error) { return database.Pool.Begin(ctx) }, "read committed", "off"},
	} {
		t.Run(scan.name, func(t *testing.T) {
			tx, err := scan.begin()
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			var isolation, readOnly string
			if err := tx.QueryRow(ctx, `select current_setting('transaction_isolation'), current_setting('transaction_read_only')`).
				Scan(&isolation, &readOnly); err != nil {
				t.Fatalf("read the transaction's isolation and access mode: %v", err)
			}
			if isolation != scan.isolation || readOnly != scan.readOnly {
				t.Errorf("transaction_isolation = %q and transaction_read_only = %q, want %q and %q", isolation, readOnly, scan.isolation, scan.readOnly)
			}
			if scan.readOnly != "on" {
				return
			}
			var refused *store.SnapshotError
			if !strings.HasSuffix(scan.name, " at a cut") {
				if _, err := tx.Exec(ctx, `update issues set title = title where false`); !errors.As(err, &refused) {
					t.Errorf("a write in the transaction answered %v, want the Snapshot's refusal", err)
				}
			}
			if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(7304)`); !errors.As(err, &refused) || refused.Class != store.Lock {
				t.Errorf("a lock in the transaction answered %v, want the Snapshot's refusal of Lock", err)
			}
			_, err = tx.Exec(ctx, `select nextval(pg_get_serial_sequence('events', 'id'))`)
			if !store.ReadSQLState(err).Is(pgerrcode.ReadOnlySQLTransaction) {
				t.Errorf("a write that its text does not show answered %v, want SQLSTATE %s, read_only_sql_transaction", err, pgerrcode.ReadOnlySQLTransaction)
			}
		})
	}
}

func presentCountedRead(t testing.TB, ctx context.Context, database *store.Store, parameters searchkit.SearchParametersForTest) searchkit.SearchBM25ReadForTest {
	t.Helper()
	apitest.DrainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := testserver.ReadBM25ForTest(ctx, tx, parameters, searchkit.SearchStatementBound)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	if read, err = searchkit.CountBM25ForTest(ctx, tx, parameters, read); err != nil {
		t.Fatalf("run the capped count for %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	return read
}

func newCountWorld(t *testing.T) *store.Store {
	t.Helper()
	database := newLabelWorld(t)
	ctx := context.Background()
	var written pgconn.CommandTag
	err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		var err error
		written, err = tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
			select 'OTHER-' || n, 'OTHER', n, 'Orrery bulk ' || n, 'todo', jsonb_build_object('kind', 'user', 'id', 'alice'),
			       lpad(n::text, 20, '0'), now(), now()
			  from generate_series(1001, 1000 + $1::int) n`, countCrowd)
		return err
	})
	if err != nil {
		t.Fatalf("write OTHER's crowd: %v", err)
	}
	if written.RowsAffected() != countCrowd {
		t.Fatalf("wrote %d of OTHER's crowd, want %d", written.RowsAffected(), countCrowd)
	}
	apitest.DrainThenAnalyze(t, ctx, database, "analyze search_items")
	return database
}

const countCrowd = searchkit.SearchTotalCapForTest + 5
