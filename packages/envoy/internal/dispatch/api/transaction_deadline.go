package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// serverTransactionBound is how long one transaction of Dispatch's server may stay open
// (dispatch://LINUX-2406/spec#b-r-short-transactions).
const serverTransactionBound = 5 * time.Second

// errTransactionPastBound is the cause a boundedTransaction context ends with at its bound, so
// writeHandlerError tells the bound's end from the client's hang-up and from a deadline of
// another's.
var errTransactionPastBound = errors.New("the transaction ran past the bound of one server transaction")

// transactionPastBoundRefusal is the refusal a route declares where it runs its transaction under
// boundedTransaction.
var transactionPastBoundRefusal = apicode.Refusal{Condition: apicode.TransactionPastBound, Code: apicode.TransactionTimeout}

// boundedTransaction is ctx ended at serverTransactionBound from now, for a write that begins its
// transaction under it before it takes its first lock. At the bound pgx ends the statement in
// flight on the client and closes the connection, sending Postgres a cancel request, so the
// server ends the transaction then rather than when the lock's holder lets it go; the route
// answers 503 TRANSACTION_TIMEOUT (writeHandlerError). The request handed to writeHandlerError
// must carry the context, so that the refusal of a preamble the route shares is answered so too.
func boundedTransaction(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, serverTransactionBound, errTransactionPastBound)
}

// isTransactionTimeout says whether err is a statement ended at a bound: the context's deadline,
// which pgx answers with context.DeadlineExceeded, or a timeout Postgres keeps itself, which ends
// the statement with query_canceled (57014).
func isTransactionTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var pgError *pgconn.PgError
	return errors.As(err, &pgError) && pgError.Code == "57014"
}

// transactionTimeoutError is the 503 TRANSACTION_TIMEOUT of err, a failure of r, where the bound
// of a boundedTransaction context r carries ended it, and nil otherwise, or where there is no r.
// Its words do not say that nothing was written: a bound that ends while Postgres flushes the
// COMMIT, which no cancel stops, leaves the write standing, so the caller reads again to see.
func transactionTimeoutError(r *http.Request, err error) error {
	if r == nil || !isTransactionTimeout(err) || !errors.Is(context.Cause(r.Context()), errTransactionPastBound) {
		return nil
	}
	return errorf(apicode.TransactionTimeout,
		"the request ran past the %s bound of one server transaction and was stopped, so it may not have been applied; read again what it writes to see whether it was before you send it again",
		serverTransactionBound)
}
