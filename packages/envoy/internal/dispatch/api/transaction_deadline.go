package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// serverTransactionBound is how long one transaction of Dispatch's server may stay open
// (dispatch://LINUX-2406/spec#b-r-short-transactions).
const serverTransactionBound = 5 * time.Second

// errTransactionPastBound is the cause a boundedTransaction context ends with at its bound, so
// writeHandlerError tells the bound's end from the client's hang-up and from a deadline of
// another's.
var errTransactionPastBound = errors.New("the transaction ran past the bound of one server transaction")

// transactionBoundKey marks a boundedTransaction context, so begin sets Postgres's limits on each
// transaction begun under it and writeHandlerError reads those limits' ends as the bound's.
type transactionBoundKey struct{}

// The refusals a route declares where it runs its transaction under boundedTransaction.
var (
	transactionPastBoundRefusal = apicode.Refusal{Condition: apicode.TransactionPastBound, Code: apicode.TransactionTimeout}
	commitPastBoundRefusal      = apicode.Refusal{Condition: apicode.CommitPastBound, Code: apicode.TransactionOutcomeUnknown}
)

// boundedTransaction is ctx ended at serverTransactionBound from now, for a write that begins its
// transaction under it before it takes its first lock. The bound holds on both sides. Each
// transaction begun under it starts with Postgres's own limits (limitToTransactionBound), whose
// transaction_timeout ends the transaction on the server at the bound, whichever statement or lock
// wait it is in then, even where nothing of this process reaches it. At the bound pgx ends the
// statement in flight on the client, closes the connection and sends Postgres a cancel request,
// which may not arrive. The route commits through commitUnderBound and answers a failure through
// writeHandlerError, with a request that carries the context, so that a preamble the route shares
// is answered the same way. A route under it makes no second change when the same write is sent
// again, which both its 503s tell the caller.
func boundedTransaction(ctx context.Context) (context.Context, context.CancelFunc) {
	bounded, cancel := context.WithTimeoutCause(ctx, serverTransactionBound, errTransactionPastBound)
	return context.WithValue(bounded, transactionBoundKey{}, struct{}{}), cancel
}

func underTransactionBound(ctx context.Context) bool {
	return ctx.Value(transactionBoundKey{}) != nil
}

// limitToTransactionBound sets Postgres's own limits on tx, begun under the boundedTransaction
// context ctx, before tx takes its first lock, each to what is left of the bound:
// transaction_timeout, which ends the whole transaction, and the session with it, at the bound
// with the FATAL transaction_timeout (25P04), whichever statement or lock wait it is in; and
// statement_timeout and lock_timeout, which end a statement with query_canceled (57014) and a lock
// wait with lock_not_available (55P03). Those two count from each statement's and each wait's own
// start, so alone they would let a wait that starts late in the transaction run past the bound.
// What is left is read as the statement is sent and rounded up to whole milliseconds, since
// Postgres reads 0 as no limit, so each limit ends no sooner than the context's deadline: on the
// server, pgx's cancel request at that deadline ends a statement where it arrives, and
// transaction_timeout ends the transaction where it does not. It sets nothing for a context with no
// bound or no deadline.
func limitToTransactionBound(ctx context.Context, tx pgx.Tx) error {
	deadline, ok := ctx.Deadline()
	if !ok || !underTransactionBound(ctx) {
		return nil
	}
	left := max(time.Until(deadline), time.Millisecond)
	limit := strconv.FormatInt(int64((left+time.Millisecond-1)/time.Millisecond), 10) + "ms"
	_, err := tx.Exec(ctx, `select set_config('transaction_timeout', $1, true), set_config('statement_timeout', $1, true), set_config('lock_timeout', $1, true)`, limit)
	return err
}

// committer is a transaction a route commits: a pgx.Tx, or a ledger that commits one.
type committer interface {
	Commit(ctx context.Context) error
}

// commitPastBoundError is a COMMIT that pgx sent and whose answer the bound cut off. Postgres may
// have written it all: a cancel cannot stop a COMMIT already under way.
type commitPastBoundError struct {
	err error
}

func (e *commitPastBoundError) Error() string {
	return "the bound of one server transaction ended while its commit ran: " + e.err.Error()
}

func (e *commitPastBoundError) Unwrap() error { return e.err }

// commitUnderBound commits tx, begun under the boundedTransaction context ctx. A COMMIT that pgx
// sent and whose answer the bound cut off fails with *commitPastBoundError, which writeHandlerError
// answers 503 TRANSACTION_OUTCOME_UNKNOWN. A COMMIT that pgx never sent, as at a context already
// ended (pgconn.SafeToRetry) or after the transaction's commit step failed
// (*store.BeforeCommitError: the bound can end that step while its statement waits for its
// answer), and one that Postgres answered with an error, rolled back.
func commitUnderBound(ctx context.Context, tx committer) error {
	err := tx.Commit(ctx)
	var stepFailed *store.BeforeCommitError
	if err == nil || pgconn.SafeToRetry(err) || errors.As(err, &stepFailed) || !endedAtBound(ctx, err) {
		return err
	}
	return &commitPastBoundError{err: err}
}

// endedAtBound says whether err is the end of the bound of ctx, a boundedTransaction context, at
// pgx: the context's deadline, which pgx answers with context.DeadlineExceeded.
func endedAtBound(ctx context.Context, err error) bool {
	return errors.Is(err, context.DeadlineExceeded) && errors.Is(context.Cause(ctx), errTransactionPastBound)
}

// stoppedBeforeCommit says whether err, a failure under the boundedTransaction context ctx, is a
// statement the bound stopped before the transaction's COMMIT: the context's end at the bound, or
// one of Postgres's own limits that limitToTransactionBound set, query_canceled (57014),
// lock_not_available (55P03) or transaction_timeout (25P04), which Postgres can send before pgx's
// own deadline ends the read. No statement of a bounded route sets a limit of its own.
func stoppedBeforeCommit(ctx context.Context, err error) bool {
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) {
		return pgError.Code == "57014" || pgError.Code == "55P03" || pgError.Code == "25P04"
	}
	return endedAtBound(ctx, err)
}

// transactionTimeoutError is the 503 of err, a failure of r, where the bound of the
// boundedTransaction context r carries ended it, and nil otherwise, or where there is no r: 503
// TRANSACTION_OUTCOME_UNKNOWN for a COMMIT whose answer the bound cut off (commitUnderBound), which
// may have been applied; 503 TRANSACTION_TIMEOUT for a statement the bound stopped before the
// COMMIT, which rolled back and wrote nothing. Either may be sent again (boundedTransaction).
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
