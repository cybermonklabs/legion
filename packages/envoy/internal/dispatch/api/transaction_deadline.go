package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const serverTransactionBound = 5 * time.Second

var errTransactionPastBound = errors.New("the transaction ran past the bound of one server transaction")

type transactionBoundKey struct{}

var (
	transactionPastBoundRefusal = apicode.Refusal{Condition: apicode.TransactionPastBound, Code: apicode.TransactionTimeout}
	commitPastBoundRefusal      = apicode.Refusal{Condition: apicode.CommitPastBound, Code: apicode.TransactionOutcomeUnknown}
)

func boundedTransaction(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithTimeoutCause(ctx, serverTransactionBound, errTransactionPastBound)
	return context.WithValue(bounded, transactionBoundKey{}, struct{}{}), cancel
}

func underTransactionBound(ctx context.Context) bool {
	return ctx.Value(transactionBoundKey{}) != nil
}

func limitToTransactionBound(ctx context.Context, tx pgx.Tx) error {
	deadline, ok := ctx.Deadline()
	if !ok || !underTransactionBound(ctx) {
		return nil
	}
	left := max(time.Until(deadline), time.Millisecond)
	limit := strconv.FormatInt(int64((left+time.Millisecond-1)/time.Millisecond), 10) + "ms"
	_, err := tx.Exec(ctx, `with reset as materialized (
		select set_config('transaction_timeout', '0', true)
		where current_setting('transaction_timeout')::interval > $1::text::interval
	), ready as materialized (select count(*) from reset)
	select case when current_setting('transaction_timeout') = '0' then set_config('transaction_timeout', $1::text, true) end,
		case when current_setting('statement_timeout') = '0' or current_setting('statement_timeout')::interval > $1::text::interval
			then set_config('statement_timeout', $1::text, true) end,
		case when current_setting('lock_timeout') = '0' or current_setting('lock_timeout')::interval > $1::text::interval
			then set_config('lock_timeout', $1::text, true) end
	from ready`, limit)
	return err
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

func commitUnderBound(ctx context.Context, tx committer) error {
	err := tx.Commit(ctx)
	var stepFailed *store.BeforeCommitError
	if err == nil || pgconn.SafeToRetry(err) || errors.As(err, &stepFailed) || !endedAtBound(ctx, err) {
		return err
	}
	return &commitPastBoundError{err: err}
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

func valueLockRefusal(err error) error {
	if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return err
	}
	return errorf(apicode.TransactionTimeout,
		"a pull request that names what the request stores was being written for longer than %s, so the request was stopped before its commit, nothing was written, and sending it again is safe",
		store.SaveLockWait)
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
			serverTransactionBound)
	case stoppedBeforeCommit(r.Context(), err):
		return errorf(apicode.TransactionTimeout,
			"the request ran past the %s bound of one server transaction and was stopped before its commit, so nothing was written, and sending it again is safe",
			serverTransactionBound)
	}
	return nil
}
