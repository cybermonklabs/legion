package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errTransactionPastBound = errors.New("the transaction ran past the bound of one server transaction")

type transactionBoundKey struct{}

var (
	transactionPastBoundRefusal = apicode.Refusal{Condition: apicode.TransactionPastBound, Code: apicode.TransactionTimeout}
	commitPastBoundRefusal      = apicode.Refusal{Condition: apicode.CommitPastBound, Code: apicode.TransactionOutcomeUnknown}
)

func boundedTransaction(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithTimeoutCause(ctx, store.ServerTransactionBound, errTransactionPastBound)
	return context.WithValue(bounded, transactionBoundKey{}, struct{}{}), cancel
}

func underTransactionBound(ctx context.Context) bool {
	return ctx.Value(transactionBoundKey{}) != nil
}

func limitToTransactionBound(ctx context.Context, tx pgx.Tx) error {
	if !underTransactionBound(ctx) {
		return nil
	}
	return store.LimitTransactionToDeadline(ctx, tx)
}

type committer interface {
	Commit(ctx context.Context) error
}

type commitPastBoundError struct {
	err error
}

func (e *commitPastBoundError) Error() string {
	return "the bound of one server transaction ended while its commit ran: " + e.err.Error()
}

func (e *commitPastBoundError) Unwrap() error { return e.err }

type commitUnknownError struct {
	err error
}

func (e *commitUnknownError) Error() string {
	return "the commit was sent and may have been applied: " + e.err.Error()
}

func (e *commitUnknownError) Unwrap() error { return e.err }

func commitMarkingUnknown(ctx context.Context, tx committer) error {
	return markCommitUnknown(tx.Commit(ctx))
}

func markCommitUnknown(err error) error {
	var stepFailed *store.BeforeCommitError
	if err == nil || pgconn.SafeToRetry(err) || errors.As(err, &stepFailed) {
		return err
	}
	return &commitUnknownError{err: err}
}

func commitUnderBound(ctx context.Context, tx committer) error {
	return boundedCommitError(ctx, tx.Commit(ctx))
}

func boundedCommitError(ctx context.Context, err error) error {
	err = markCommitUnknown(err)
	var unknown *commitUnknownError
	switch {
	case !errors.As(err, &unknown):
		return err
	case !endedAtBound(ctx, unknown.err):
		return unknown.err
	}
	return &commitPastBoundError{err: unknown.err}
}

type boundedCommitTx struct{ pgx.Tx }

func (tx boundedCommitTx) Commit(ctx context.Context) error {
	return commitUnderBound(ctx, tx.Tx)
}

func endedAtBound(ctx context.Context, err error) bool {
	return errors.Is(err, context.DeadlineExceeded) && errors.Is(context.Cause(ctx), errTransactionPastBound)
}

func stoppedBeforeCommit(ctx context.Context, err error) bool {
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) {
		return pgError.Code == "57014" || pgError.Code == "55P03" || pgError.Code == "25P04"
	}
	return endedAtBound(ctx, err)
}

func transactionTimeoutError(r *http.Request, err error) error {
	if r == nil || !underTransactionBound(r.Context()) {
		return nil
	}
	var commit *commitPastBoundError
	switch {
	case errors.As(err, &commit):
		return errorf(apicode.TransactionOutcomeUnknown,
			"the %s bound of one server transaction ended while the request's commit ran, so it may have been applied: a read shows whether it was, and sending it again is safe, since a second send makes no second change",
			store.ServerTransactionBound)
	case stoppedBeforeCommit(r.Context(), err):
		return errorf(apicode.TransactionTimeout,
			"the request ran past the %s bound of one server transaction and was stopped before its commit, so nothing was written, and sending it again is safe",
			store.ServerTransactionBound)
	}
	return nil
}
