package pgmigrate

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

// reboundTargetDatabase creates a self-contained database holding guarded (with an unreviewed
// AFTER INSERT trigger), other_plain (same columns, no trigger) and invalidation_probe (untouched
// by the rename swap, used to drain pending sinval messages in the paused census backend).
func reboundTargetDatabase(t *testing.T, ctx context.Context) *pgx.Conn {
	t.Helper()
	return fixtureDatabase(t, ctx, "pgmigrate_write_target_snapshot", "write-target snapshot tests", `
		create table schema_migrations (version bigint primary key);
		insert into schema_migrations (version) values (1);
		create function guard_body() returns trigger language plpgsql as $$
		begin raise exception 'an unread trigger body ran'; end $$;
		create table guarded (id integer primary key, kind text, target text);
		insert into guarded values (1, 'seed', 'value');
		create trigger installed_guard after insert on guarded for each row
			when (new.kind = 'copied_from' and new.target = 'ask') execute function guard_body();
		create table other_plain (id integer primary key, kind text, target text);
		insert into other_plain values (1, 'seed', 'value');
		create table invalidation_probe (id integer primary key);
		insert into invalidation_probe values (1);
	`)
}

type writeTargetSnapshotEvent struct {
	reached bool
	report  *Report
	err     error
}

type writeTargetSnapshotBarrier struct {
	wantName        string
	probeOID        uint32
	hits            atomic.Int32
	events          chan writeTargetSnapshotEvent
	release         chan struct{}
	observedLiveOID uint32
	probeErr        error
}

// matchesWriteTargetQuery recognizes writeRelationOIDQuery whether its first argument is a bare
// sanitized name string or the snapshot resolver's text[] payload whose first element is that name.
func matchesWriteTargetQuery(sql string, args []any, wantName string) bool {
	if sql != writeRelationOIDQuery || len(args) == 0 {
		return false
	}
	switch first := args[0].(type) {
	case string:
		return first == wantName
	case []string:
		return len(first) > 0 && first[0] == wantName
	}
	return false
}

func (b *writeTargetSnapshotBarrier) before(ctx context.Context, tx pgx.Tx, sql string, args []any) {
	if !matchesWriteTargetQuery(sql, args, b.wantName) {
		return
	}
	if b.hits.Add(1) != 1 {
		return
	}
	b.events <- writeTargetSnapshotEvent{reached: true}
	select {
	case <-b.release:
	case <-ctx.Done():
		return
	}
	if ctx.Err() != nil {
		return
	}
	var probeSize int64
	if err := tx.QueryRow(ctx, "select pg_catalog.pg_relation_size($1::oid)", b.probeOID).Scan(&probeSize); err != nil {
		b.probeErr = err
		return
	}
	if err := tx.QueryRow(ctx, "select coalesce(pg_catalog.to_regclass($1)::oid, 0::oid)", b.wantName).Scan(&b.observedLiveOID); err != nil {
		b.probeErr = err
	}
}

// writeTargetSnapshotTx wraps the census transaction and every nested savepoint, forwarding every
// query unchanged while pausing once before the second statement's target resolution query.
type writeTargetSnapshotTx struct {
	pgx.Tx
	barrier *writeTargetSnapshotBarrier
}

func (s *writeTargetSnapshotTx) Begin(ctx context.Context) (pgx.Tx, error) {
	nested, err := s.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &writeTargetSnapshotTx{Tx: nested, barrier: s.barrier}, nil
}

func (s *writeTargetSnapshotTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	s.barrier.before(ctx, s.Tx, sql, args)
	return s.Tx.Exec(ctx, sql, args...)
}

func (s *writeTargetSnapshotTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	s.barrier.before(ctx, s.Tx, sql, args)
	return s.Tx.Query(ctx, sql, args...)
}

func (s *writeTargetSnapshotTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	s.barrier.before(ctx, s.Tx, sql, args)
	return s.Tx.QueryRow(ctx, sql, args...)
}

// Renaming public.guarded and public.other_plain in a swap after the census established its
// repeatable-read snapshot rebinds the live to_regclass lookup for "public"."guarded" to another
// valid OID. The paused census must refuse the write as unread rather than omitting the firing
// second statement, and a fresh census after the swap must judge the new state normally.
func TestCensusRefusesAWriteTargetReboundAfterItsSnapshot(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	conn := reboundTargetDatabase(t, ctx)

	var guardedOID, otherPlainOID, probeOID uint32
	if err := conn.QueryRow(ctx,
		`select 'public.guarded'::regclass::oid, 'public.other_plain'::regclass::oid, 'public.invalidation_probe'::regclass::oid`,
	).Scan(&guardedOID, &otherPlainOID, &probeOID); err != nil {
		t.Fatalf("read initial table OIDs: %v", err)
	}
	if guardedOID == 0 || otherPlainOID == 0 || probeOID == 0 || guardedOID == otherPlainOID {
		t.Fatalf("unexpected initial OIDs: guarded=%d other_plain=%d probe=%d", guardedOID, otherPlainOID, probeOID)
	}

	const candidate = "insert into guarded (id, kind, target) values (2, 'waits_on_person', 'value'); " +
		"insert into public.guarded (id, kind, target) values (3, 'copied_from', 'ask');"

	barrier := &writeTargetSnapshotBarrier{
		wantName: `"public"."guarded"`,
		probeOID: probeOID,
		events:   make(chan writeTargetSnapshotEvent, 2),
		release:  make(chan struct{}),
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(barrier.release) }) }
	finished := false
	t.Cleanup(func() {
		release()
		if !finished {
			testwait.Receive(t, "the released census to return before its connection closes", barrier.events)
		}
	})

	go func() {
		report, err := (Locking{}).Census(ctx, conn,
			[]Migration{{Version: 2, Name: "0002_target_rebound.up.sql", SQL: candidate}},
			"schema_migrations", CensusOptions{TableLimit: 1, readThrough: func(tx pgx.Tx) pgx.Tx {
				return &writeTargetSnapshotTx{Tx: tx, barrier: barrier}
			}})
		barrier.events <- writeTargetSnapshotEvent{report: report, err: err}
	}()

	event := testwait.Receive(t, "the census to pause before resolving public.guarded", barrier.events)
	if !event.reached {
		finished = true
		t.Fatalf("the census returned without reaching the write-target barrier: report %+v, error %v", event.report, event.err)
	}

	other := connect(t, ctx, conn.Config().ConnString())
	swap, err := other.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = swap.Rollback(context.Background()) }()
	if _, err := swap.Exec(ctx, `
		alter table public.guarded rename to guarded_swap_tmp;
		alter table public.other_plain rename to guarded;
		alter table public.guarded_swap_tmp rename to other_plain;
	`); err != nil {
		t.Fatalf("swap guarded and other_plain while the census waits: %v", err)
	}
	if err := swap.Commit(ctx); err != nil {
		t.Fatalf("commit the table rename swap: %v", err)
	}

	var swappedGuardedOID, swappedOtherOID uint32
	if err := other.QueryRow(ctx,
		`select 'public.guarded'::regclass::oid, 'public.other_plain'::regclass::oid`,
	).Scan(&swappedGuardedOID, &swappedOtherOID); err != nil {
		t.Fatalf("read swapped table OIDs: %v", err)
	}
	if swappedGuardedOID != otherPlainOID || swappedOtherOID != guardedOID {
		t.Fatalf("rename swap must exchange OIDs cleanly while both names stay valid: before=(%d,%d) after=(%d,%d)",
			guardedOID, otherPlainOID, swappedGuardedOID, swappedOtherOID)
	}

	release()
	event = testwait.Receive(t, "the census paused at the write-target barrier to return", barrier.events)
	finished = true

	if hits := barrier.hits.Load(); hits != 1 {
		t.Fatalf("write-target barrier hits = %d, want 1", hits)
	}
	if barrier.probeErr != nil {
		t.Fatalf("drain sinval and observe live target inside paused census backend: %v", barrier.probeErr)
	}
	if barrier.observedLiveOID != otherPlainOID {
		t.Fatalf("paused census backend observed live to_regclass(\"public\".\"guarded\") = %d, want swapped other_plain OID %d",
			barrier.observedLiveOID, otherPlainOID)
	}
	if event.reached || event.err != nil || event.report == nil || len(event.report.Pending) != 1 {
		t.Fatalf("the paused census did not return one pending migration: %+v", event)
	}

	pausedEntry := event.report.Pending[0]
	t.Logf("paused census: refusals %q; tables %+v", pausedEntry.Refusals, pausedEntry.Tables)
	pausedTable, found := tableNamed(pausedEntry, "guarded")
	if !found || !pausedTable.Exists || pausedTable.Bytes <= 1 || pausedEntry.TableSizeExemption != "" || pausedEntry.ConcurrentIndex {
		t.Fatalf("paused census must judge guarded above the one-byte limit by bounded writes: %+v", pausedEntry)
	}
	if pausedTable.BoundedWrites != 0 || !refusalSays(pausedEntry, "unread", "different relation OIDs", "statement 2", "installed_guard") {
		t.Fatalf("paused census must refuse rebound target as unread naming statement 2 and installed_guard: %+v, table %+v", pausedEntry, pausedTable)
	}

	// Fresh census after the rename swap judges the new state normally: guarded now refers to
	// the triggerless table (formerly other_plain), while other_plain holds installed_guard.
	freshCandidate := censusOf(t, ctx, conn, []string{candidate})[0]
	freshGuarded, found := tableNamed(freshCandidate, "guarded")
	if !found || !freshGuarded.Exists || freshGuarded.Bytes <= 1 || len(freshCandidate.Refusals) != 0 ||
		freshGuarded.BoundedWrites != 2 || len(freshGuarded.Triggers) != 0 {
		t.Fatalf("fresh census after swap must admit candidate on triggerless guarded: %+v, table %+v", freshCandidate, freshGuarded)
	}

	freshOther := censusOf(t, ctx, conn, []string{
		"insert into other_plain (id, kind, target) values (2, 'copied_from', 'ask')",
	})[0]
	otherTable, found := tableNamed(freshOther, "other_plain")
	if !found || !otherTable.Exists || otherTable.Bytes <= 1 || otherTable.BoundedWrites != 0 ||
		!refusalSays(freshOther, "installed_guard") {
		t.Fatalf("fresh census after swap must refuse firing insert into other_plain naming installed_guard: %+v, table %+v", freshOther, otherTable)
	}
}
