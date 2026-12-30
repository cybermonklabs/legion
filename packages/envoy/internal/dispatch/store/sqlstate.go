package store

import (
	"context"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
)

type SQLState = sqlstate.State

type Cancellation = sqlstate.Cancellation

const (
	NotCanceled = sqlstate.NotCanceled
	TimedOut    = sqlstate.TimedOut
	CallerLeft  = sqlstate.CallerLeft
)

const TransactionTimeout = sqlstate.TransactionTimeout

func ReadSQLState(err error) SQLState { return sqlstate.Read(err) }

func SQLStateOf(code string) SQLState { return sqlstate.Of(code) }

func ReadCancellation(ctx context.Context, err error) Cancellation {
	return sqlstate.ReadCancellation(ctx, err)
}

func ClientLeft(ctx context.Context, err error) bool { return sqlstate.ClientLeft(ctx, err) }

// cancelRequested reports whether err's chain holds Postgres's 57014 "canceling statement due to
// user request", the answer to a cancel request, as against a statement_timeout's, which shares the
// code: StatementCancels counts the foreign ones. A server whose lc_messages words it in another
// language answers false, and nothing counts there.
func cancelRequested(err error) bool {
	state := ReadSQLState(err)
	return state.Is(pgerrcode.QueryCanceled) && state.PgError().Message == "canceling statement due to user request"
}

func TextNamesSQLState(text string, codes ...string) bool { return sqlstate.InText(text, codes...) }
