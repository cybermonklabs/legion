//go:build !testhooks

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type attemptConflict struct{}

type transactionConflict struct{}

func (*Attempt) faulted(sql string, args []any) (string, []any) { return sql, args }

func (*Attempt) faultedBatch(batch *pgx.Batch) *pgx.Batch { return batch }

func (*transactionState) faulted(sql string, args []any) (string, []any) { return sql, args }

func (*transactionState) faultedBatch(batch *pgx.Batch, _ []Class) *pgx.Batch { return batch }

func (*transactionState) faultCommit(context.Context, bool) error { return nil }

func (*classedTx) faultCopy(context.Context) error { return nil }
