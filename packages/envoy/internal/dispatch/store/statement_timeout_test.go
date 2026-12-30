package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestStatementTimeoutSettingWritesWholeMilliseconds(t *testing.T) {
	t.Parallel()
	for bound, want := range map[time.Duration]string{
		15 * time.Second:               "set local statement_timeout = 15000",
		time.Minute:                    "set local statement_timeout = 60000",
		90 * time.Second:               "set local statement_timeout = 90000",
		2*time.Minute + 40*time.Second: "set local statement_timeout = 160000",
		500 * time.Microsecond:         "set local statement_timeout = 1",
		0:                              "set local statement_timeout = 1",
	} {
		if got := StatementTimeoutSetting(bound); got != want {
			t.Errorf("StatementTimeoutSetting(%v) = %q, want %q", bound, got, want)
		}
	}

	t.Run("Postgres takes it", func(t *testing.T) {
		ctx := context.Background()
		tx, err := openTestStore(t).Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		minute := StatementTimeoutSetting(time.Minute)
		if _, err := tx.Exec(ctx, minute); err != nil {
			t.Fatalf("%s: %v", minute, err)
		}
		var held string
		if err := tx.QueryRow(ctx, "show statement_timeout").Scan(&held); err != nil {
			t.Fatalf("show statement_timeout: %v", err)
		}
		if held != "1min" {
			t.Errorf("after %s the transaction holds statement_timeout %q, want 1min", minute, held)
		}
		under := StatementTimeoutSetting(500 * time.Microsecond)
		if _, err := tx.Exec(ctx, under); err != nil {
			t.Errorf("%s: %v", under, err)
		}
	})
}

func TestAtLeastMillisecondsRoundsUp(t *testing.T) {
	t.Parallel()
	for d, want := range map[time.Duration]int64{
		500 * time.Microsecond:             1,
		time.Millisecond:                   1,
		time.Millisecond + time.Nanosecond: 2,
		500 * time.Millisecond:             500,
	} {
		if got := AtLeastMilliseconds(d); got != want {
			t.Errorf("AtLeastMilliseconds(%v) = %d, want %d", d, got, want)
		}
	}
}

type queuedRecorder struct {
	pgx.Tx
	sent []string
}

func (r *queuedRecorder) SendBatch(_ context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		r.sent = append(r.sent, queued.SQL)
	}
	return unreadResults{}
}

type unreadResults struct{ pgx.BatchResults }

func (unreadResults) Close() error { return nil }

func TestEachLockWaitHelperSendsItsLockUnchanged(t *testing.T) {
	t.Parallel()
	for _, lock := range []string{
		`select pg_advisory_xact_lock(hashtext($1))`,
		`select  1 from issues where key = $1 for no key update`,
	} {
		for _, helper := range []struct {
			name string
			send func(context.Context, pgx.Tx) error
		}{
			{"ExecLockWait", func(ctx context.Context, tx pgx.Tx) error { return ExecLockWait(ctx, tx, lock, "LOCK-1") }},
			{"ExecLockWaitTag", func(ctx context.Context, tx pgx.Tx) error {
				_, err := ExecLockWaitTag(ctx, tx, lock, "LOCK-1")
				return err
			}},
			{"QueueLockWait and SendBatch", func(ctx context.Context, tx pgx.Tx) error {
				batch := &LockBatch{}
				QueueLockWait(batch, "take the lock", lock, "LOCK-1")
				return SendBatch(ctx, tx, batch)
			}},
			{"a write phase's QueueLockWait", func(ctx context.Context, tx pgx.Tx) error {
				batch := NewWriteBatch(ctx)
				batch.QueueLockWait("take the lock", lock, "LOCK-1")
				return batch.Send(ctx, tx)
			}},
		} {
			tx := &queuedRecorder{}
			if err := helper.send(t.Context(), tx); err != nil {
				t.Errorf("%s of %q: %v", helper.name, lock, err)
			}
			want := []string{SaveStatementTimeout, LiftDefaultStatementTimeout, lock, RestoreStatementTimeout}
			if !slices.Equal(tx.sent, want) {
				t.Errorf("%s of %q sent %q, want %q", helper.name, lock, tx.sent, want)
			}
		}
	}
}
