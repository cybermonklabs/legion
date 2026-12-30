package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireKeptItems(t *testing.T, db *store.Store, items, current int64) {
	t.Helper()
	report, err := Coverage(t.Context(), db, configuredIdentity)
	if err != nil {
		t.Fatal(err)
	}
	if got := report.Total; got.Items != items || got.Current != current || got.Lacking != items-current || got.Failed != 0 || (got.OldestLackingSeconds != nil) != (items > current) {
		t.Fatalf("coverage = %+v, want %d items, %d current, %d lacking and no failures", got, items, current, items-current)
	}
}

func TestCoverageKeepsExactCountsBeforeActivation(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	requireKeptItems(t, db, 0, 0)
	seedEveryKind(t, db.Pool, "KEPT")
	requireKeptItems(t, db, 6, 0)
	embedRowAs(t, db.Pool, issueKind, "KEPT-1", configuredIdentity)
	requireKeptItems(t, db, 6, 1)
	mustExec(t, db.Pool, `update issues set title = 'A committed edit before any worker starts' where key = 'KEPT-1'`)
	requireKeptItems(t, db, 6, 0)
}

func TestRefusedLegacyWorkKeepsCoverageAndEveryRetiredObject(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	enqueueWindow(t, db.Pool, "document_block", "kept-only", "b1", "Text only the older upkeep records", "b1")
	before, err := store.RetiredUpkeepStanding(t.Context(), db.Pool)
	if err != nil || len(before) == 0 {
		t.Fatalf("older objects before activation: %v, %v", before, err)
	}
	if err := store.RequireOlderUpkeepSettled(t.Context(), db.Pool); !errors.Is(err, store.ErrOlderUpkeepOwed) {
		t.Fatalf("activation eligibility = %v, want legacy-only work refused", err)
	}
	stop := headCoverageWorker(t, db, nil)()
	testwait.Eventually(t, "the legacy-only work to prevent activation", func() bool {
		var refused bool
		if err := db.Pool.QueryRow(t.Context(), `select not marking and activated_at is null
			from search_upkeep_state where id`).Scan(&refused); err != nil {
			t.Fatal(err)
		}
		return refused
	})
	stop()
	if _, err := db.RetireSearchUpkeep(t.Context()); !errors.Is(err, store.ErrOlderUpkeepOwed) {
		t.Fatalf("retirement before activation = %v, want legacy-only work refused", err)
	}
	after, err := store.RetiredUpkeepStanding(t.Context(), db.Pool)
	if err != nil || strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("refused retirement changed the older objects: before %v, after %v, %v", before, after, err)
	}
	requireKeptItems(t, db, 1, 0)
}

type keptBeforeStatement func(*pgx.Conn, string)

func (before keptBeforeStatement) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	before(conn, strings.ToLower(strings.TrimSpace(data.SQL)))
	return ctx
}

func (keptBeforeStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func beginKeptRetirement(t *testing.T, db *store.Store) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	mustExec(t, tx, `lock table public.search_upkeep_switched in exclusive mode`)
	return tx
}

func finishKeptRetirement(t *testing.T, tx pgx.Tx) {
	t.Helper()
	mustExec(t, tx, `insert into search_upkeep_issues (key, has_text, matched, model, dead, waited_since)
		select * from search_upkeep_issue_classes(null)`)
	mustExec(t, tx, `delete from search_upkeep_marks`)
	mustExec(t, tx, `insert into search_upkeep_counts (kind, model, matched, dead, items)
		values ('issue', '', false, false, 1)`)
	mustExec(t, tx, `update search_upkeep_state set marking = true, activated_at = now(), ages_filled_at = now() where id`)
	mustExec(t, tx, kepttriggers.DropSQL)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCoverageWaitingForRetirementReadsTheCommittedSwitch(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedIssue(t, db, "RACE", "RACE-1", "An issue counted on both sides of retirement")
	retirement := beginKeptRetirement(t, db)
	reader := make(chan uint32, 1)
	traced := storetest.TracedStore(t, db, keptBeforeStatement(func(conn *pgx.Conn, sql string) {
		if strings.HasPrefix(sql, "begin") {
			reader <- conn.PgConn().PID()
		}
	}))
	type answer struct {
		report model.SearchCoverage
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		report, err := Coverage(t.Context(), traced, configuredIdentity)
		answered <- answer{report, err}
	}()
	pid := testwait.Receive(t, "the coverage transaction to start", reader)
	if got, early := storetest.WaitForQueuedBehind(t, retirement, pid, answered); early {
		t.Fatalf("coverage answered before retirement released the switch: %+v, %v", got.report, got.err)
	}
	finishKeptRetirement(t, retirement)
	got := testwait.Receive(t, "coverage to read after retirement commits", answered)
	if got.err != nil || got.report.Total.Items != 1 || got.report.Total.Lacking != 1 || got.report.Total.OldestLackingSeconds == nil {
		t.Fatalf("coverage after the retirement it waited for = %+v, %v, want the one lacking issue", got.report.Total, got.err)
	}
	requireKeptItems(t, db, 1, 0)
	if err := (CountsDeps{Store: db}).fold(t.Context()); err != nil {
		t.Fatalf("fold after physical retirement = %v", err)
	}
}

func TestKeptFoldRechecksTheSwitchAfterWaitingForRetirement(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedIssue(t, db, "FOLD", "FOLD-1", "A write committed before retirement")
	retirement := beginKeptRetirement(t, db)
	reader := make(chan uint32, 1)
	traced := storetest.TracedStore(t, db, keptBeforeStatement(func(conn *pgx.Conn, sql string) {
		if strings.HasPrefix(sql, "begin") {
			reader <- conn.PgConn().PID()
		}
	}))
	answered := make(chan error, 1)
	go func() { answered <- (CountsDeps{Store: traced}).fold(t.Context()) }()
	pid := testwait.Receive(t, "the fold transaction to start", reader)
	if err, early := storetest.WaitForQueuedBehind(t, retirement, pid, answered); early {
		t.Fatalf("fold answered before retirement released the switch: %v", err)
	}
	finishKeptRetirement(t, retirement)
	if err := testwait.Receive(t, "the fold to stop after retirement commits", answered); err != nil {
		t.Fatalf("fold after the retirement it waited for = %v", err)
	}
	requireKeptItems(t, db, 1, 0)
}

func TestKeptCoverageAndFoldHoldRetirementOff(t *testing.T) {
	t.Parallel()
	for _, work := range []struct {
		name string
		run  func(context.Context, *store.Store) error
	}{
		{"coverage", func(ctx context.Context, db *store.Store) error {
			_, err := Coverage(ctx, db, configuredIdentity)
			return err
		}},
		{"fold", func(ctx context.Context, db *store.Store) error {
			return (CountsDeps{Store: db}).fold(ctx)
		}},
	} {
		t.Run(work.name, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			seedIssue(t, db, "HELD", "HELD-1", "A counted issue")
			statements := 0
			traced := storetest.TracedStore(t, db, keptBeforeStatement(func(_ *pgx.Conn, sql string) {
				if !strings.Contains(sql, "search_coverage_counts") && !strings.Contains(sql, "search_coverage_deltas") {
					return
				}
				statements++
				err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), `lock table public.search_upkeep_switched in exclusive mode nowait`)
					return err
				})
				var refused *pgconn.PgError
				if !errors.As(err, &refused) || refused.Code != pgerrcode.LockNotAvailable {
					t.Errorf("retirement could take the switch during %s: %v", work.name, err)
				}
			}))
			if err := work.run(t.Context(), traced); err != nil {
				t.Fatal(err)
			}
			if statements == 0 {
				t.Fatal("the fixture reached no kept-count read or fold")
			}
		})
	}
}

func TestKeptFoldRestoresCoverageAtTheDeltaBound(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedEveryKind(t, db.Pool, "BOUND")
	deps := CountsDeps{Store: db}
	if err := deps.fold(t.Context()); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db.Pool, `insert into search_coverage_deltas (kind, model, matched, dead, items)
		select 'issue', '', false, false, case when g % 2 = 0 then -1 else 1 end
		from generate_series(1, $1::int) g`, coverageDeltaBound)
	requireKeptItems(t, db, 6, 0)
	seedIssue(t, db, "BOUND", "BOUND-2", "One real addition past the read bound")
	if _, err := Coverage(t.Context(), db, configuredIdentity); !errors.Is(err, ErrCoverageFoldBehind) {
		t.Fatalf("coverage past the delta bound = %v, want %v", err, ErrCoverageFoldBehind)
	}
	if err := deps.fold(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireKeptItems(t, db, 7, 0)
	var left int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from search_coverage_deltas`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("unfolded rows after the fold = %d, %v", left, err)
	}
	if err := deps.fold(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireKeptItems(t, db, 7, 0)
}

func TestCoverageKeepsExactCountsAfterTheRealRetirement(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedIssue(t, db, "REAL", "REAL-1", "A current source before the real switch")
	requireKeptItems(t, db, 1, 0)
	stop := headCoverageWorker(t, db, nil)()
	waitForHeadCoverage(t, db)
	stop()
	if _, err := db.RetireSearchUpkeep(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireKeptItems(t, db, 1, 0)
	mustExec(t, db.Pool, `update issues set title = 'A write after physical retirement' where key = 'REAL-1'`)
	requireKeptItems(t, db, 1, 0)
	if err := (CountsDeps{Store: db}).fold(t.Context()); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db.Pool, `update search_upkeep_state set activated_at = null, ages_filled_at = null where id`)
	if _, err := Coverage(t.Context(), db, configuredIdentity); !errors.Is(err, ErrCoverageNotFilled) {
		t.Fatalf("coverage after an offline activation reset = %v, want %v", err, ErrCoverageNotFilled)
	}
}

type betweenRetiredParts struct {
	session atomic.Pointer[pgx.Conn]
	parts   int
	run     func()
}

func (b *betweenRetiredParts) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_try_advisory_lock") {
		b.session.Store(conn)
	}
	if conn == b.session.Load() && (data.SQL == "commit" || strings.HasPrefix(data.SQL, "drop index concurrently")) {
		b.parts++
	}
	return ctx
}

func (b *betweenRetiredParts) TraceQueryEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	if conn == b.session.Load() && conn.PgConn().TxStatus() == 'I' {
		b.run()
	}
}

const retiredPartsProject = "PART"

func writeEveryCountedTable(t *testing.T, db *store.Store, number int) {
	t.Helper()
	key := fmt.Sprintf("%s-%d", retiredPartsProject, number)
	seedIssue(t, db, retiredPartsProject, key, "An issue written between two parts")
	document := seedSpec(t, db.Pool, retiredPartsProject, key, "A spec written between two parts")
	mustExec(t, db.Pool, `select embedding_windows_enqueue('document_block', $1,
		'[{"suffix":"b1","text":"A window written between two parts","covers":["b1"]}]')`, document)
	if number > 1 {
		withCoverageWrite(t, db, func(tx pgx.Tx) {
			saveHeadIssueVector(t, tx, fmt.Sprintf("%s-%d", retiredPartsProject, number-1), configuredIdentity)
		})
	}
	headWindowVector(t, db.Pool, key+"#stored", foreignIdentity, "A window stored between two parts", "2025-01-01")
	insertComponent(t, db.Pool, retiredPartsProject, key, 907)
	insertCheckResult(t, db.Pool, key, document)
	mustExec(t, db.Pool, `insert into handoffs (issue_key, phase, version, body, author)
		values ($1, 'implement', 1, '{}', '{"kind":"user","id":"alice"}')`, key)
}

func requireCoverageCountsItsSource(t *testing.T, db *store.Store, stage string) {
	t.Helper()
	storetest.WithCoverageComparison(t, db, true, func(time.Time) {
		tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		for _, identity := range []string{configuredIdentity, foreignIdentity, ""} {
			want, _ := coverageRowsOf(t, tx, headCoverageQuery, identity)
			got, _ := reportRowsOf(readHeadCoverage(t, db, identity))
			if !slices.Equal(got, want) {
				t.Errorf("%s, identity %q:\n report %s\n source %s", stage, identity, strings.Join(got, "\n        "), strings.Join(want, "\n        "))
			}
		}
	})
}

func TestCoverageCountsItsSourceBetweenEveryTwoRetiredParts(t *testing.T) {
	t.Parallel()
	db := storetest.WithCoverageClock(t, storetest.Open(t))
	seedEveryCoverageState(t, db)
	enqueueLegacyFixtures(t, db)
	seedComponentsArchitecture(t, db.Pool, retiredPartsProject, 907)
	stop := headCoverageWorker(t, db, nil)()
	waitForHeadCoverage(t, db)
	stop()

	standing := func() []string {
		names, err := store.RetiredUpkeepStanding(t.Context(), db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	left, states := standing(), 0
	requireCoverageCountsItsSource(t, db, "before the first part")
	between := &betweenRetiredParts{run: func() {
		after := standing()
		if slices.Equal(after, left) {
			return
		}
		gone := left[:len(left)-len(after)]
		left = after
		states++
		requireCoverageCountsItsSource(t, db, fmt.Sprintf("once %q are gone", gone))
		writeEveryCountedTable(t, db, states)
		requireCoverageCountsItsSource(t, db, fmt.Sprintf("after the writes once %q are gone", gone))
	}}
	if _, err := storetest.TracedStore(t, db, between).RetireSearchUpkeep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 || states == 0 || states != between.parts {
		t.Errorf("coverage was compared in %d states between the %d parts of the retirement, which left %q", states, between.parts, left)
	}
}
