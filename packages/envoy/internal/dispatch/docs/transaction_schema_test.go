//go:build testhooks

package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestATransactionSchemaRetryRollsBackItsRowsBeforeRetrying(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table transaction_schema_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	_, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		attempts++
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer tx.Rollback(ctx)
		batch := &pgx.Batch{}
		batch.Queue(`insert into transaction_schema_probe values ($1)`, attempts)
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return struct{}{}, err
		}
		if attempts == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, tx.Commit(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	var rows, attempt int
	if err := database.Pool.QueryRow(ctx, `select count(*), min(attempt) from transaction_schema_probe`).Scan(&rows, &attempt); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || attempt != 2 {
		t.Fatalf("stored rows=%d attempt=%d, want only the second attempt", rows, attempt)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnInstallDuringABeforeCommitStepRepeatsTheTransaction(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
	}{
		{"the step succeeds", nil},
		{"the step fails", errors.New("the step wrote no mark")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := serveCalloutKindUncreatable(t)
			if _, err := database.Pool.Exec(context.Background(), `create table transaction_schema_probe (attempt integer, marked boolean not null default false)`); err != nil {
				t.Fatal(err)
			}
			attempts, steps := 0, 0
			ctx := store.WithBeforeCommit(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
				steps++
				if _, err := tx.Exec(ctx, `update transaction_schema_probe set marked = true`); err != nil {
					return err
				}
				if steps > 1 {
					return nil
				}
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
					return err
				}
				return tc.failure
			})
			_, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
				attempts++
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					return struct{}{}, err
				}
				tx = FenceTransactionSchema(ctx, tx)
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, `insert into transaction_schema_probe (attempt) values ($1)`, attempts); err != nil {
					return struct{}{}, err
				}
				return struct{}{}, tx.Commit(ctx)
			})
			if err != nil {
				t.Fatal(err)
			}
			var rows, attempt int
			var marked bool
			if err := database.Pool.QueryRow(context.Background(), `select count(*), min(attempt), bool_and(marked) from transaction_schema_probe`).Scan(&rows, &attempt, &marked); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || attempt != 2 || !marked || steps != 2 {
				t.Fatalf("stored rows=%d attempt=%d marked=%t after %d steps, want only the second attempt, marked by the second step", rows, attempt, marked, steps)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestTwoSchemaMovesLeaveNoTransactionRows(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table transaction_schema_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	_, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		attempts++
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ($1)`, attempts); err != nil {
			return struct{}{}, err
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, attempts)); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, tx.Commit(ctx)
	})
	if !errors.Is(err, ErrSchemaChangedDuringWrite) {
		t.Fatalf("refusal=%v, want the retryable schema refusal", err)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from transaction_schema_probe`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("stored %d rows after two installs, want none", rows)
	}
}

type ambiguousSchemaCommit struct {
	pgx.Tx
	after func() error
}

func (tx ambiguousSchemaCommit) Commit(ctx context.Context) error {
	if err := tx.Tx.Commit(ctx); err != nil {
		return err
	}
	return tx.after()
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnAmbiguousTransactionCommitIsNeverRetriedAfterAnInstall(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table transaction_schema_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	ambiguous := errors.New("the commit response was lost")
	attempts := 0
	_, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		attempts++
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, ambiguousSchemaCommit{Tx: tx, after: func() error {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				return err
			}
			return ambiguous
		}})
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ($1)`, attempts); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, tx.Commit(ctx)
	})
	if !errors.Is(err, ambiguous) {
		t.Fatalf("commit error=%v, want the lost response", err)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from transaction_schema_probe`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || attempts != 1 {
		t.Fatalf("stored rows=%d attempts=%d, want one committed attempt", rows, attempts)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnInstallInvalidatesATransactionRefusalBeforeItEscapes(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table transaction_schema_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("the old schema refuses this write")
	attempts := 0
	_, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		attempts++
		if attempts == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, refused
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ($1)`, attempts); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, tx.Commit(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	var attempt int
	if err := database.Pool.QueryRow(ctx, `select attempt from transaction_schema_probe`).Scan(&attempt); err != nil {
		t.Fatal(err)
	}
	if attempt != 2 {
		t.Fatalf("stored attempt=%d, want the new schema's accepted second attempt", attempt)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAFencedWriteKeepsItsTurnUntilItsPublishIsOver(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	lock := func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner("DOC-1"))
	}
	next := make(chan error, 1)
	if _, err := UnderTransactionSchema(t.Context(), func(ctx context.Context) (struct{}, error) {
		tx, err := database.Pool.BeginInTurn(ctx, lock)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer tx.Rollback(ctx)
		published := store.HoldTurn(tx)
		defer published()
		if err := tx.Commit(ctx); err != nil {
			return struct{}{}, err
		}
		go func() {
			tx, err := database.Pool.BeginInTurn(ctx, lock)
			if err == nil {
				err = tx.Rollback(ctx)
			}
			next <- err
		}()
		if err, early := storetest.AwaitWriterInMemory(t, database, "the next writer", next); early {
			t.Errorf("the next writer ended with %v during the publish, want it to wait for its turn", err)
			next <- err
		}
		return struct{}{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the next writer once the publish is over", next); err != nil {
		t.Errorf("the next writer ended with %v, want its turn", err)
	}
}
