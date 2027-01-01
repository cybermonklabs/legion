//go:build !testhooks

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type attemptConflict struct{}

type transactionConflict struct{}

func (*attemptConflict) faulted(sql string, args []any) (string, []any) { return sql, args }

func (*attemptConflict) faultedBatch(batch *pgx.Batch) *pgx.Batch { return batch }

func faultedOpening(_ context.Context, batch *pgx.Batch) *pgx.Batch { return batch }

func (*transactionConflict) faulted(_ *transactionState, sql string, args []any) (string, []any) {
	return sql, args
}

func (*transactionConflict) faultedBatch(_ *transactionState, batch *pgx.Batch, _ []Class) *pgx.Batch {
	return batch
}

func (*transactionConflict) faultedCommit(_ *transactionState, commit func(context.Context, bool) error) func(context.Context, bool) error {
	return commit
}

func (*transactionConflict) faultedCopy(_ *transactionState, tx pgx.Tx) pgx.Tx { return tx }
