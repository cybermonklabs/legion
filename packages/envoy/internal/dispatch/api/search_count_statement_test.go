package api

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

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func presentPageParams(parameters searchParameters, meaning bool) searchBM25Params {
	window := searchSince
	if parameters.until != nil {
		window = searchUntil
	}
	base, seen := 9, searchSeenParam
	if meaning {
		base, seen = 12, searchMeaningSeenParam
	}
	if window == searchUntil {
		seen++
	}
	return searchBM25ParamsFor(base, seen, window)
}

func presentPageStatement(parameters searchParameters, meaning bool) string {
	statements := parameters.statements()
	several, until := parameters.projectScope() == searchSeveralProjects, parameters.until != nil
	if !meaning {
		switch {
		case several && until:
			return statements.keywordSeveralUntil
		case several:
			return statements.keywordSeveral
		case until:
			return statements.keywordUntil
		}
		return statements.keyword
	}
	switch {
	case several && until:
		return statements.meaningSeveralJoinedUntil
	case until:
		return statements.meaningJoinedUntil
	case several:
		statement, _ := meaningStatementForSeveral(statements, parameters.filtered())
		return statement
	}
	statement, _ := meaningStatementFor(statements, parameters.project, parameters.filtered())
	return statement
}

func presentPageArguments(ctx context.Context, parameters searchParameters, meaning bool) []any {
	if meaning {
		return searchMeaningQueryArguments(ctx, parameters, queryVector(), "count-statement-test")
	}
	return searchQueryArguments(ctx, parameters)
}

func inStatementCount(t testing.TB, page string, parameters searchParameters, meaning bool) string {
	t.Helper()
	p := presentPageParams(parameters, meaning)
	bound := "counted as (select " + searchParam(p.count) + "::bigint as matched)"
	if parameters.missingIndexes.Has(searchBM25CountIndex) {
		if strings.Contains(page, bound) {
			t.Fatalf("the page statement read around the count's missing index binds a count it cannot have:\n%s", page)
		}
		return page
	}
	if strings.Count(page, bound) != 1 {
		t.Fatalf("the page statement binds no one count (%s):\n%s", bound, page)
	}
	counted := "counted as (select (" + searchBM25CountSQL(parameters.projectScope(), parameters.kinds.candidateKinds(), p) + ") as matched, " +
		searchParam(p.count) + "::bigint as bound)"
	return strings.Replace(page, bound, counted, 1)
}

func presentCountedRead(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters) searchBM25Read {
	t.Helper()
	drainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(ctx, tx, parameters, SearchStatementBound)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", parameters.text, err)
	}
	if read, err = countBM25(ctx, tx, parameters, read); err != nil {
		t.Fatalf("run the capped count for %q: %v", parameters.text, err)
	}
	return read
}

const countCrowd = searchTotalCap + 5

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
	drainThenAnalyze(t, ctx, database, "analyze search_items")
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
	narrowed := func(p *searchParameters) { p.author, p.since, p.until = "alice", &since, &until }
	rows := []struct {
		name     string
		text     string
		project  string
		projects []string
		narrow   func(*searchParameters)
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
				parameters := searchParameters{text: row.text, project: row.project, projects: row.projects, limit: searchDefaultLimit,
					who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, missingIndexes: form.missing}
				if row.narrow != nil {
					row.narrow(&parameters)
				}
				read := presentCountedRead(t, ctx, database, parameters)
				if counts := form.missing == 0; counts != (read.matched != nil) {
					t.Fatalf("countBM25 counted in a statement of its own: %t, want %t", read.matched != nil, counts)
				}
				page := presentPageStatement(parameters, row.meaning)
				arguments := searchBM25StatementArguments(presentPageArguments(ctx, parameters, row.meaning), read, true)
				got := readStatementAnswer(t, ctx, database, page, arguments, nil)
				want := readStatementAnswer(t, ctx, database, inStatementCount(t, page, parameters, row.meaning), arguments, nil)
				if want.total == 0 {
					t.Fatalf("the page statement with its count inside counts nothing for %q: the fixture tests no row", row.text)
				}
				if row.capped && form.missing == 0 && want.total < searchTotalCap {
					t.Fatalf("the page statement with its count inside answers total %d, want the cap of %d: the fixture reaches no cap",
						want.total, searchTotalCap)
				}
				if !slices.Equal(got.rows, want.rows) {
					t.Errorf("with the count statement's answer the page answers total %d, reach %d, %v; with its count inside total %d, reach %d, %v",
						got.total, got.reachable, got.rows, want.total, want.reachable, want.rows)
				}
			})
		}
	}
	t.Run("control: a count one more than the count statement's", func(t *testing.T) {
		parameters := searchParameters{text: "orrery", project: "SCOPE", limit: searchDefaultLimit,
			who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
		read := presentCountedRead(t, ctx, database, parameters)
		if read.matched == nil {
			t.Fatal("countBM25 ran no count statement, which the control needs")
		}
		wrong := *read.matched + 1
		read.matched = &wrong
		page := presentPageStatement(parameters, false)
		got := readStatementAnswer(t, ctx, database, page, searchBM25StatementArguments(presentPageArguments(ctx, parameters, false), read, true), nil)
		want := readStatementAnswer(t, ctx, database, inStatementCount(t, page, parameters, false),
			searchBM25StatementArguments(presentPageArguments(ctx, parameters, false), read, true), nil)
		if slices.Equal(got.rows, want.rows) || got.total != want.total+1 {
			t.Errorf("with a count one more the page answers total %d, with its count inside %d: want one more, and the comparison to see it",
				got.total, want.total)
		}
	})
}

type pageStatementWrite struct {
	mu    sync.Mutex
	page  string
	write func()
}

func (h *pageStatementWrite) arm(page string, write func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.page, h.write = page, write
}

func (h *pageStatementWrite) armed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.write != nil
}

func (h *pageStatementWrite) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.mu.Lock()
	var write func()
	if h.write != nil && data.SQL == h.page {
		write, h.write = h.write, nil
	}
	h.mu.Unlock()
	if write != nil {
		write()
	}
	return ctx
}

func (h *pageStatementWrite) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func searchResultIDs(response displaymodel.SearchResponse) []string {
	ids := make([]string, len(response.Results))
	for index, result := range response.Results {
		ids[index] = result.Kind + "/" + result.ID
	}
	return ids
}

// A search of the present reads its capped count and its page statement in one snapshot: its
// transaction is REPEATABLE READ (beginSearchScan), so a write committed in another connection
// between the count statement and the page statement changes neither the total nor the page, which
// both answer the snapshot's search, the one answered before the write. The write hides one of
// SCOPE's comments, a hit of the search, as the page statement starts (pageStatementWrite). The
// same steps the runner takes (readBM25, countBM25, the page statement) run once more in a
// transaction of the test's own under REPEATABLE READ, which must agree, and under READ COMMITTED,
// the control, where the page statement sees the write and the count did not: the total counts the
// hidden comment and the page and its reach do not hold it. Each run hides another comment, and a
// search after it no longer finds that comment, so each write committed.
func TestAWriteBetweenTheCountAndThePageChangesNeither(t *testing.T) {
	t.Parallel()
	hook := &pageStatementWrite{}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{tracer: hook})
	scope := createInteractionIssue(t, handler, "SCOPE", "Orrery calibration", "The orrery drifts by a degree.")
	createProjectIssue(t, handler, "SCOPE", "Orrery gear train", "The orrery's gears need oiling.")
	comments := make([]string, 3)
	for index := range comments {
		comments[index] = searchComment(t, handler, scope.Key, "alice", "The orrery case is cracked, note "+string(rune('a'+index))+".")
	}
	awaitBackgroundWrites(t, served)
	ctx := context.Background()
	drainSearchItems(t, ctx, database)
	runner := directServer(deps)
	parameters := searchParameters{text: "orrery", project: "SCOPE", limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	page := presentPageStatement(parameters, false)
	search := func(t *testing.T) displaymodel.SearchResponse {
		t.Helper()
		response, err := runner.runKeywordSearch(withHeldViewer(ctx, everyProjectViewer), parameters, searchStatementBound)
		if err != nil {
			t.Fatalf("run the search: %v", err)
		}
		return response
	}
	steps := func(level pgx.TxIsoLevel) func(*testing.T) displaymodel.SearchResponse {
		return func(t *testing.T) displaymodel.SearchResponse {
			t.Helper()
			tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: level})
			if err != nil {
				t.Fatalf("begin the transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := tx.Exec(ctx, strings.Join(searchScanSettings(parameters.readScan(searchKeywordScan), searchStatementBound), "; ")); err != nil {
				t.Fatalf("set the search's settings: %v", err)
			}
			read, err := readBM25(ctx, tx, parameters, searchStatementBound)
			if err != nil {
				t.Fatalf("run the bm25 read: %v", err)
			}
			if read, err = countBM25(ctx, tx, parameters, read); err != nil {
				t.Fatalf("run the capped count: %v", err)
			}
			rows, err := tx.Query(ctx, page, searchBM25StatementArguments(searchQueryArguments(ctx, parameters), read, true)...)
			if err != nil {
				t.Fatalf("run the page statement: %v", err)
			}
			response, err := scanSearchRows(rows, parameters.text, parameters.limit, parameters.offset, false)
			if err != nil {
				t.Fatalf("read the page statement: %v", err)
			}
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
			hook.arm(page, func() {
				_, written = database.Pool.Exec(context.Background(), `update comments set deleted_at = now() where id = $1`, comments[index])
			})
			got := run.search(t)
			if hook.armed() {
				t.Fatal("the page statement never started, so the write never ran")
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
				t.Errorf("with %s hidden between the count and the page the search answers total %d, reach %d, %v; want the snapshot's total %d, reach %d, %v",
					hidden, got.Total, got.Reachable, searchResultIDs(got), snapshot.Total, snapshot.Reachable, searchResultIDs(snapshot))
			}
			if !run.agrees && (got.Total != snapshot.Total || got.Reachable != snapshot.Reachable-1 || slices.Contains(searchResultIDs(got), hidden)) {
				t.Errorf("under READ COMMITTED the search answers total %d, reach %d, %v; want the count's total %d beside a page and reach of %d without %s",
					got.Total, got.Reachable, searchResultIDs(got), snapshot.Total, snapshot.Reachable-1, hidden)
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
	_, database, deps := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	served := directServer(deps)
	oneProject := searchParameters{text: "orrery", project: "ORRERY", limit: searchDefaultLimit, viewer: everyProjectViewer}
	cut := databaseCut(t, database)
	atCut := oneProject
	atCut.versions = &store.TextVersions{Cut: cut.Time()}
	for _, scan := range []struct {
		name      string
		begin     func() (pgx.Tx, error)
		isolation string
		readOnly  string
	}{
		{"keyword search of the present", func() (pgx.Tx, error) {
			return served.beginKeywordRead(ctx, oneProject, searchStatementBound)
		}, "repeatable read", "on"},
		{"meaning search of the present", func() (pgx.Tx, error) {
			return served.beginMeaningRead(ctx, oneProject, searchStatementBound)
		}, "repeatable read", "on"},
		{"related-item check", func() (pgx.Tx, error) { return served.beginMeaningScan(ctx) }, "repeatable read", "on"},
		{"keyword search at a cut", func() (pgx.Tx, error) {
			return served.beginKeywordRead(asof.WithCut(ctx, cut), atCut, searchStatementBound)
		}, "repeatable read", "on"},
		{"meaning search at a cut", func() (pgx.Tx, error) {
			return served.beginMeaningRead(asof.WithCut(ctx, cut), atCut, searchStatementBound)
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
