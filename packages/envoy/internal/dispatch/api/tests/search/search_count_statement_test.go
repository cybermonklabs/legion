//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func presentPageParams(parameters searchkit.SearchParametersForTest, meaning bool) searchkit.SearchBM25ParamsForTest {
	window := searchkit.SearchSinceForTest
	if (*searchkit.SearchParametersUntilForTest(&parameters)) != nil {
		window = searchkit.SearchUntilForTest
	}
	base, seen := 9, searchkit.SearchSeenParamForTest
	if meaning {
		base, seen = 12, searchkit.SearchMeaningSeenParamForTest
	}
	if window == searchkit.SearchUntilForTest {
		seen++
	}
	return searchkit.SearchBM25ParamsForForTest(base, seen, window)
}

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

func inStatementCount(t testing.TB, page string, parameters searchkit.SearchParametersForTest, meaning bool) string {
	t.Helper()
	p := presentPageParams(parameters, meaning)
	bound := "counted as (select " + searchkit.SearchParamForTest(searchkit.SearchBM25ParamsCountForTest(&p)) + "::bigint as matched)"
	if (*searchkit.SearchParametersMissingIndexesForTest(&parameters)).Has(searchkit.SearchBM25CountIndexForTest) {
		if strings.Contains(page, bound) {
			t.Fatalf("the page statement read around the count's missing index binds a count it cannot have:\n%s", page)
		}
		return page
	}
	if strings.Count(page, bound) != 1 {
		t.Fatalf("the page statement binds no one count (%s):\n%s", bound, page)
	}
	counted := "counted as (select (" + searchkit.SearchBM25CountSQLForTest(searchkit.SearchParametersProjectScopeForTest(parameters), searchkit.SearchKindsCandidateKindsForTest((*searchkit.SearchParametersKindsForTest(&parameters))), p) + ") as matched, " +
		searchkit.SearchParamForTest(searchkit.SearchBM25ParamsCountForTest(&p)) + "::bigint as bound)"
	return strings.Replace(page, bound, counted, 1)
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

const countCrowd = searchkit.SearchTotalCapForTest + 5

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

// A search of the present runs its capped count as a statement of its own (countBM25) and binds
// its answer to the page statement, which answers the same rows, total, reach and cap as the page
// statement with the count inside it (inStatementCount): for a search of one project, of a capped
// one, of several projects, capped or not, of every project, capped, of conditions alone and
// narrowed by an author and a date window with its end, keyword and meaning, and in the count's
// form over the fused hits while its GIN index is missing, where no count statement runs. The
// control binds a count one more than the count statement's and must see the page statement's
// answer change.
// If this test fails because it is brittle, delete it.
func TestTheCountStatementAnswersTheTotalsTheInStatementCountDid(t *testing.T) {
	t.Parallel()
	database := newCountWorld(t)
	ctx := context.Background()
	since, until := time.Now().Add(-24*time.Hour), time.Now().Add(24*time.Hour)
	narrowed := func(p *searchkit.SearchParametersForTest) {
		(*searchkit.SearchParametersAuthorForTest(p)), (*searchkit.SearchParametersSinceForTest(p)), (*searchkit.SearchParametersUntilForTest(p)) = "alice", &since, &until
	}
	rows := []struct {
		name     string
		text     string
		project  string
		projects []string
		narrow   func(*searchkit.SearchParametersForTest)
		meaning  bool
		capped   bool
	}{
		{"one project", "orrery", "SCOPE", nil, nil, false, false},
		{"another project, capped", "orrery", "OTHER", nil, nil, false, true},
		{"several projects", "orrery", "", []string{"SCOPE", "THIRD"}, nil, false, false},
		{"several projects, capped", "orrery", "", []string{"OTHER", "THIRD"}, nil, false, true},
		{"every project, capped", "orrery", "", nil, nil, false, true},
		{"conditions alone, one project", "-ferryboat", "SCOPE", nil, nil, false, false},
		{"narrowed by author and a window with its end, one project", "orrery", "SCOPE", nil, narrowed, false, false},
		{"narrowed by author and a window with its end, several projects", "orrery", "", []string{"OTHER", "THIRD"}, narrowed, false, true},
		{"meaning, one project", "orrery", "SCOPE", nil, nil, true, false},
		{"meaning, several projects", "orrery", "", []string{"SCOPE", "THIRD"}, nil, true, false},
		{"meaning, every project, capped", "orrery", "", nil, nil, true, true},
		{"meaning, narrowed, one project", "orrery", "SCOPE", nil, narrowed, true, false},
	}
	for _, form := range countForms(t) {
		for _, row := range rows {
			t.Run(form.name+", "+row.name, func(t *testing.T) {
				parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: row.text, Project: row.project, Projects: row.projects, Limit: searchkit.SearchDefaultLimitForTest,
					Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, MissingIndexes: form.missing})
				if row.narrow != nil {
					row.narrow(&parameters)
				}
				read := presentCountedRead(t, ctx, database, parameters)
				if counts := form.missing == 0; counts != ((*searchkit.SearchBM25ReadMatchedForTest(&read)) != nil) {
					t.Fatalf("countBM25 counted in a statement of its own: %t, want %t", (*searchkit.SearchBM25ReadMatchedForTest(&read)) != nil, counts)
				}
				page := presentPageStatement(parameters, row.meaning)
				arguments := searchkit.SearchBM25StatementArgumentsForTest(presentPageArguments(ctx, parameters, row.meaning), read, true)
				got := apitest.ReadStatementAnswer(t, ctx, database, page, arguments, nil)
				want := apitest.ReadStatementAnswer(t, ctx, database, inStatementCount(t, page, parameters, row.meaning), arguments, nil)
				if want.Total == 0 {
					t.Fatalf("the page statement with its count inside counts nothing for %q: the fixture tests no row", row.text)
				}
				if row.capped && form.missing == 0 && want.Total < searchkit.SearchTotalCapForTest {
					t.Fatalf("the page statement with its count inside answers total %d, want the cap of %d: the fixture reaches no cap",
						want.Total, searchkit.SearchTotalCapForTest)
				}
				if !slices.Equal(got.Rows, want.Rows) {
					t.Errorf("with the count statement's answer the page answers total %d, reach %d, %v; with its count inside total %d, reach %d, %v",
						got.Total, got.Reachable, got.Rows, want.Total, want.Reachable, want.Rows)
				}
			})
		}
	}
	t.Run("control: a count one more than the count statement's", func(t *testing.T) {
		parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "orrery", Project: "SCOPE", Limit: searchkit.SearchDefaultLimitForTest,
			Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
		read := presentCountedRead(t, ctx, database, parameters)
		if (*searchkit.SearchBM25ReadMatchedForTest(&read)) == nil {
			t.Fatal("countBM25 ran no count statement, which the control needs")
		}
		wrong := *(*searchkit.SearchBM25ReadMatchedForTest(&read)) + 1
		(*searchkit.SearchBM25ReadMatchedForTest(&read)) = &wrong
		page := presentPageStatement(parameters, false)
		got := apitest.ReadStatementAnswer(t, ctx, database, page, searchkit.SearchBM25StatementArgumentsForTest(presentPageArguments(ctx, parameters, false), read, true), nil)
		want := apitest.ReadStatementAnswer(t, ctx, database, inStatementCount(t, page, parameters, false),
			searchkit.SearchBM25StatementArgumentsForTest(presentPageArguments(ctx, parameters, false), read, true), nil)
		if slices.Equal(got.Rows, want.Rows) || got.Total != want.Total+1 {
			t.Errorf("with a count one more the page answers total %d, with its count inside %d: want one more, and the comparison to see it",
				got.Total, want.Total)
		}
	})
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
	page := presentPageStatement(parameters, false)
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
