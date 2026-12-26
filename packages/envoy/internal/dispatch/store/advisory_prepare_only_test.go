package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func TestPreparingALaterPartsWriteNeverStartsAWriteOrdinalOrCommitMark(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, "create table registry_prepare_only (id int)"); err != nil {
		t.Fatal(err)
	}
	var records []RanStatement
	marks := 0
	ctx, attempt := WithAttempt(ObserveStatements(ctx, func(statement RanStatement) { records = append(records, statement) }))
	ctx = WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { marks++; return nil })
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var batch WriteBatch
	queue := func(sql string) { batch.Queue("lift a split wait", sql) }
	restore := advisorystore.QueueLift(&batch.batch, queue)
	const writeSQL = "insert into registry_prepare_only values ($1)"
	batch.Queue("oversized read", "select length($1::text)", strings.Repeat("x", sendBound+1))
	buildErr := errors.New("the later write's arguments are unavailable")
	batch.QueueBuilt("do not execute the prepared write", writeSQL, func() ([]any, error) { return nil, buildErr })
	restore()
	if err := batch.Send(ctx, tx); !errors.Is(err, buildErr) {
		t.Fatalf("send returned %v, want the later builder's error", err)
	}
	prepared := false
	for _, statement := range records {
		if statement.SQL == writeSQL {
			if statement.Phase != StatementPrepare {
				t.Fatalf("unsent write recorded as %+v, want preparation only", statement)
			}
			prepared = true
		}
	}
	if !prepared {
		t.Fatal("the first part did not prepare its span's later write")
	}
	if attempt.WritingTransactions() != 0 {
		t.Fatalf("preparation started %d writing transactions, want none", attempt.WritingTransactions())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if marks != 0 || attempt.MadeDurable() {
		t.Fatalf("preparation caused %d commit marks or durable=%t, want neither", marks, attempt.MadeDurable())
	}
}
