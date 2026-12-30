package api

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func boundedTransaction(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithTimeoutCause(ctx, core.ServerTransactionBound, core.ErrTransactionPastBound)
	return context.WithValue(bounded, core.TransactionBoundKey{}, struct{}{}), cancel
}

func commitUnderBound(ctx context.Context, tx core.Committer) error {
	return boundedCommitError(ctx, tx.Commit(ctx))
}

func boundedCommitError(ctx context.Context, err error) error {
	err = core.MarkCommitUnknown(err)
	var unknown *core.CommitUnknownError
	switch {
	case !errors.As(err, &unknown):
		return err
	case !core.EndedAtBound(ctx, unknown.Err):
		return unknown.Err
	}
	return &core.CommitPastBoundError{Err: unknown.Err}
}

type boundedCommitTx struct{ pgx.Tx }

func (tx boundedCommitTx) Commit(ctx context.Context) error {
	return commitUnderBound(ctx, tx.Tx)
}
