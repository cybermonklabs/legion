package store

import (
	"context"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
)

type SQLState = sqlstate.State

type Cancellation = sqlstate.Cancellation

const (
	NotCanceled = sqlstate.NotCanceled
	TimedOut    = sqlstate.TimedOut
	CallerLeft  = sqlstate.CallerLeft
)

func ReadSQLState(err error) SQLState { return sqlstate.Read(err) }

func SQLStateOf(code string) SQLState { return sqlstate.Of(code) }

func ReadCancellation(ctx context.Context, err error) Cancellation {
	return sqlstate.ReadCancellation(ctx, err)
}

func ClientLeft(ctx context.Context, err error) bool { return sqlstate.ClientLeft(ctx, err) }

// EndedByClient reports whether err ended work on ctx because the client of the request or the
// socket that ctx belongs to left: ClientLeft reads err as its caller's close, and that caller is
// the client (accesslog.ClientEnded), not the server, which also cancels contexts of its own. Code
// that holds the request's ResponseWriter asks accesslog.ClosedByClient, which marks its line too.
func EndedByClient(ctx context.Context, err error) bool {
	return ClientLeft(ctx, err) && accesslog.ClientEnded(ctx)
}

func cancelRequested(err error) bool {
	state := ReadSQLState(err)
	return state.Is(pgerrcode.QueryCanceled) && state.PgError().Message == "canceling statement due to user request"
}

func TextNamesSQLState(text string, codes ...string) bool { return sqlstate.InText(text, codes...) }
