package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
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

// A transaction that two installs overtake stores what its third attempt wrote and nothing of
// the two before it.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestATransactionTwoInstallsOvertakeStoresItsThirdAttemptAlone(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `create table transaction_schema_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	made, err := UnderTransactionSchema(ctx, func(ctx context.Context) (int, error) {
		attempts++
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return 0, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ($1)`, attempts); err != nil {
			return 0, err
		}
		if attempts <= 2 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, attempts)); err != nil {
				return 0, err
			}
		}
		return attempts, tx.Commit(ctx)
	})
	if err != nil || made != 3 {
		t.Fatalf("the transaction answered attempt %d, %v; want the third's answer", made, err)
	}
	var rows, attempt int
	if err := database.Pool.QueryRow(ctx, `select count(*), coalesce(min(attempt), 0) from transaction_schema_probe`).Scan(&rows, &attempt); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || attempt != 3 {
		t.Fatalf("stored rows=%d attempt=%d, want only the third attempt", rows, attempt)
	}
}

// Once its caller's context has ended, a transaction that an install overtakes answers the
// context's error, makes no further attempt and stores nothing.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestAnOvertakenTransactionEndsWithItsCaller(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	if _, err := database.Pool.Exec(context.Background(), `create table transaction_schema_probe (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	attempts := 0
	_, err := UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
		attempts++
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return struct{}{}, err
		}
		tx = FenceTransactionSchema(ctx, tx)
		defer tx.Rollback(context.Background())
		if _, err := tx.Exec(ctx, `insert into transaction_schema_probe values ($1)`, attempts); err != nil {
			return struct{}{}, err
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
			return struct{}{}, err
		}
		cancel()
		return struct{}{}, tx.Commit(ctx)
	})
	if !errors.Is(err, context.Canceled) || IsTransactionSchemaChanged(err) || attempts != 1 {
		t.Fatalf("the transaction answered %v after %d attempts, want %v after one", err, attempts, context.Canceled)
	}
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from transaction_schema_probe`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("stored %d rows for a caller that ended, want none", rows)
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
