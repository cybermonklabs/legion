package pgmigrate

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The test below uses only seams that a census reading each guard through pg_get_triggerdef has
// too (CensusOptions.readThrough, installedInsertTriggersQuery and the bounded-write fixtures), so
// this file judges such a census unchanged: a deparser reads pg_trigger under a catalog snapshot
// of its own, and the test fails on its assertion there rather than on a build or a setup.

// guardSnapshotEvent signals either that the census has reached its guard read, before sending
// it, or that it has returned. One channel lets the test fail if the census returns without
// reaching the barrier, rather than waiting for a barrier that will never be reached.
type guardSnapshotEvent struct {
	reached bool
	report  *Report
	err     error
}

// guardSnapshotBarrier holds the census once, before the first statement that supplies a guard,
// until the test releases it.
type guardSnapshotBarrier struct {
	once    sync.Once
	events  chan guardSnapshotEvent
	release chan struct{}
}

func (b *guardSnapshotBarrier) before(ctx context.Context, sql string) {
	if sql != installedInsertTriggersQuery {
		return
	}
	b.once.Do(func() {
		b.events <- guardSnapshotEvent{reached: true}
		select {
		case <-b.release:
		case <-ctx.Done():
		}
	})
}

// guardSnapshotTx forwards every actual catalog query and its results unchanged, pausing only
// before the first installedInsertTriggersQuery. Every transaction Begin returns is wrapped too:
// classifier.read sends that query inside a savepoint.
type guardSnapshotTx struct {
	pgx.Tx
	barrier *guardSnapshotBarrier
}

func (s *guardSnapshotTx) Begin(ctx context.Context) (pgx.Tx, error) {
	nested, err := s.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &guardSnapshotTx{Tx: nested, barrier: s.barrier}, nil
}

func (s *guardSnapshotTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	s.barrier.before(ctx, sql)
	return s.Tx.Exec(ctx, sql, args...)
}

func (s *guardSnapshotTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	s.barrier.before(ctx, sql)
	return s.Tx.Query(ctx, sql, args...)
}

func (s *guardSnapshotTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	s.barrier.before(ctx, sql)
	return s.Tx.QueryRow(ctx, sql, args...)
}

// CREATE OR REPLACE TRIGGER keeps the trigger's oid. The census must nevertheless judge the guard
// of its own repeatable-read snapshot, not the replacement's, even when the name, events, timing,
// level, function and enablement are unchanged. The barrier is before installedInsertTriggersQuery,
// the first statement that supplies the guard (the stored tgqual, or a census's deparsed
// definition), after the earlier catalog reads established the census's snapshot. A second
// connection replaces only the WHEN condition there and commits before the paused read goes on.
// Forward, the old guard fires for the candidate and the new one does not, so the paused census
// must refuse; in reverse it must admit. A fresh census before the replacement admits a candidate
// the original guard is false for, proving the clause is supported, and a fresh one afterward
// judges the replacement. The rows share one database and run one after another.
func TestCensusReadsGuardMetadataFromOneSnapshot(t *testing.T) {
	t.Parallel()
	conn := installedGuardDatabase(t, testwait.Context(t))
	for _, row := range []struct {
		name, original, replacement string
		pausedAdmits                bool
	}{
		{"forward", "waits_on_person", "copied_from", false},
		{"reverse", "copied_from", "waits_on_person", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			if _, err := conn.Exec(ctx, `drop table if exists guarded cascade;
				create table guarded (kind text, target text);
				insert into guarded values ('seed', 'value');
				create trigger installed_guard after insert on guarded for each row
				when (new.kind = '`+row.original+`') execute function guard_body()`); err != nil {
				t.Fatal(err)
			}
			check := func(stage string, entry MigrationCensus, admit bool) {
				t.Helper()
				t.Logf("%s: refusals %q; tables %+v", stage, entry.Refusals, entry.Tables)
				table, found := tableNamed(entry, "guarded")
				if !found || !table.Exists || table.Bytes <= 1 || entry.TableSizeExemption != "" || entry.ConcurrentIndex {
					t.Fatalf("%s must judge guarded above the one-byte limit by bounded writes: %+v", stage, entry)
				}
				if admit {
					if len(entry.Refusals) != 0 || table.BoundedWrites != 1 ||
						!slices.Equal(table.Triggers, []string{"installed_guard"}) {
						t.Fatalf("%s must admit one bounded write beside installed_guard: %+v", stage, entry)
					}
				} else if table.BoundedWrites != 0 || !refusalSays(entry, "installed_guard") {
					t.Fatalf("%s must refuse naming installed_guard: %+v", stage, entry)
				}
			}
			// First prove the original clause is supported: it is false for this candidate,
			// identical to the race's candidate except for kind.
			check("original false control", censusOf(t, ctx, conn,
				[]string{"insert into guarded (kind, target) values ('other', 'value')"})[0], true)

			type witness struct {
				oid, function uint32
				mask          int32
				enabled, qual string
			}
			readWitness := func(connection *pgx.Conn) witness {
				t.Helper()
				var held witness
				if err := connection.QueryRow(ctx, `select oid, tgtype::int, tgfoid, tgenabled::text, tgqual::text
					from pg_trigger where tgrelid = 'guarded'::regclass and tgname = 'installed_guard'`).
					Scan(&held.oid, &held.mask, &held.function, &held.enabled, &held.qual); err != nil {
					t.Fatalf("read the installed trigger witness: %v", err)
				}
				return held
			}
			before := readWitness(conn)
			if before.mask != 5 || before.enabled != "O" || before.qual == "" {
				t.Fatalf("the control must be an enabled, guarded AFTER ROW INSERT trigger: %+v", before)
			}
			const candidate = "insert into guarded (kind, target) values ('waits_on_person', 'value')"
			barrier := &guardSnapshotBarrier{events: make(chan guardSnapshotEvent, 2), release: make(chan struct{})}
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(barrier.release) }) }
			finished := false
			t.Cleanup(func() {
				release()
				if !finished {
					testwait.Receive(t, "the released census to return before its connection is used again", barrier.events)
				}
			})
			go func() {
				report, err := (Locking{}).Census(ctx, conn,
					[]Migration{{Version: 2, Name: "0002_guard_snapshot.up.sql", SQL: candidate}},
					"schema_migrations", CensusOptions{TableLimit: 1, readThrough: func(tx pgx.Tx) pgx.Tx {
						return &guardSnapshotTx{Tx: tx, barrier: barrier}
					}})
				barrier.events <- guardSnapshotEvent{report: report, err: err}
			}()
			event := testwait.Receive(t, "the census to pause before its first installed-trigger guard read", barrier.events)
			if !event.reached {
				finished = true
				t.Fatalf("the census returned without reaching the guard-read barrier: report %+v, error %v", event.report, event.err)
			}

			other := connect(t, ctx, conn.Config().ConnString())
			replacement, err := other.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = replacement.Rollback(context.Background()) }()
			if _, err := replacement.Exec(ctx, `create or replace trigger installed_guard after insert on guarded for each row
				when (new.kind = '`+row.replacement+`') execute function guard_body()`); err != nil {
				t.Fatalf("replace the trigger while the census waits before its guard read: %v", err)
			}
			if err := replacement.Commit(ctx); err != nil {
				t.Fatalf("commit the trigger replacement: %v", err)
			}
			after := readWitness(other)
			t.Logf("guard witnesses before=%+v after=%+v", before, after)
			if before.oid != after.oid || before.mask != after.mask || before.function != after.function ||
				before.enabled != after.enabled || before.qual == after.qual || after.qual == "" {
				t.Fatalf("replacement must change only the guard, preserving oid, tgtype, tgfoid and tgenabled: before=%+v after=%+v", before, after)
			}
			release()
			event = testwait.Receive(t, "the census paused at the guard-read barrier to return", barrier.events)
			finished = true
			if event.reached || event.err != nil || event.report == nil || len(event.report.Pending) != 1 {
				t.Fatalf("the paused census did not return one pending migration: %+v", event)
			}
			check("paused census", event.report.Pending[0], row.pausedAdmits)
			check("fresh census", censusOf(t, ctx, conn, []string{candidate})[0], !row.pausedAdmits)
		})
	}
}
