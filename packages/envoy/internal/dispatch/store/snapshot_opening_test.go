package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/poolguard"
)

type snapshotAcquireTrace struct {
	*sentTrips
	before func()
}

func (s *snapshotAcquireTrace) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if s.before != nil {
		before := s.before
		s.before = nil
		before()
	}
	return ctx
}

func TestReadSnapshotSendsTheOpeningBatchThatItJudged(t *testing.T) {
	t.Parallel()
	trace := &snapshotAcquireTrace{sentTrips: &sentTrips{}}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	first := &pgx.Batch{}
	var got int
	item := first.Queue("select $1::int", 7)
	item.QueryRow(func(row pgx.Row) error { return row.Scan(&got) })
	trace.before = func() {
		item.SQL = "select pg_advisory_xact_lock(7304)"
		item.Arguments[0] = 99
	}
	read, err := database.Pool.ReadSnapshot(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Rollback(context.Background())
	if trace.before != nil {
		t.Fatal("the acquisition callback never ran")
	}
	if got != 7 {
		t.Fatalf("the private opening batch answered %d, want the judged argument 7", got)
	}
	if err := read.Commit(t.Context(), &pgx.Batch{}); err != nil {
		t.Fatal(err)
	}
}

func TestAReadSnapshotKeepsItsConnectionUntilItEnds(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	})
	last := &pgx.Batch{}
	last.Queue("select 1")
	for name, end := range map[string]func(context.Context, *ReadSnapshot) error{
		"commit alone":              func(ctx context.Context, read *ReadSnapshot) error { return read.Commit(ctx, &pgx.Batch{}) },
		"commit behind a last read": func(ctx context.Context, read *ReadSnapshot) error { return read.Commit(ctx, last) },
		"rollback":                  func(ctx context.Context, read *ReadSnapshot) error { read.Rollback(ctx); return nil },
	} {
		ctx := poolguard.WithTransactionTracking(t.Context())
		read, err := database.Pool.ReadSnapshot(ctx, &pgx.Batch{})
		if err != nil {
			t.Fatal(err)
		}
		defer read.Rollback(context.Background())
		tx := read.Tx()
		if !poolguard.HoldsPooledConnection(ctx) || database.Pool.Stat().AcquiredConns() != 1 || BackendPID(tx) == 0 {
			t.Fatalf("%s: the open snapshot holds no marked connection", name)
		}
		if err := end(ctx, read); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if poolguard.HoldsPooledConnection(ctx) || database.Pool.Stat().AcquiredConns() != 0 {
			t.Fatalf("%s kept the connection", name)
		}
		for held, ended := range map[string]pgx.Tx{"the transaction taken before the end": tx, "the snapshot's transaction": read.Tx()} {
			if _, err := ended.Exec(ctx, "select 1"); !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatalf("%s, %s: %v, want ErrTxClosed", name, held, err)
			}
		}
		if ended := read.Tx(); BackendPID(ended) != 0 || TxStatus(ended) != 'I' || ConnClosed(ended) {
			t.Fatalf("%s: the ended snapshot reports a connection", name)
		}
	}
}

func TestASnapshotRefusesAnIsolationDowngradeBeforeItsFirstRead(t *testing.T) {
	t.Parallel()
	database := openTestStoreWithPool(t, func(*pgxpool.Config) {})
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, "create table snapshot_isolation_rows (id int)"); err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{
		"set local transaction_isolation = 'read committed'",
		`set "TRANSACTION_ISOLATION" = 'read committed'`,
		`set local U&"transaction\005Fisolation" = 'read committed'`,
	} {
		t.Run(setting, func(t *testing.T) {
			tx, err := database.Pool.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			var refused *SnapshotError
			if _, err := tx.Exec(ctx, setting); !errors.As(err, &refused) {
				t.Errorf("isolation setting answered %v, want SnapshotError", err)
			}
			var before, after int
			if err := tx.QueryRow(ctx, "select count(*) from snapshot_isolation_rows").Scan(&before); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, "insert into snapshot_isolation_rows values (1)"); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(ctx, "select count(*) from snapshot_isolation_rows").Scan(&after); err != nil {
				t.Fatal(err)
			}
			if before != after {
				t.Errorf("the Snapshot changed from %d to %d rows after a concurrent commit", before, after)
			}
		})
	}
}
