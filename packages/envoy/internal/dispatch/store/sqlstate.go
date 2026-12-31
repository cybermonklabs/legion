package store

import (
	"context"
	"errors"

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

// EndedByClient reports whether err ended work on ctx because the client of the request that ctx
// belongs to left, because the read deadline ended that request, or because the socket that ctx
// belongs to ended: ClientLeft reads err as its caller's close, and accesslog.ClientEnded and
// accesslog.EndedByReadDeadline say whose close it is. Each end of a socket counts as
// its client's, also one that the server makes: a restart, a maximum age, a credential refused. A
// context that the server cancels alone, as it does to stop one subscription, does not count. Code
// that holds the request's ResponseWriter asks accesslog.ClosedByClient, which marks its line too.
func EndedByClient(ctx context.Context, err error) bool {
	return errors.Is(err, accesslog.ErrReadDeadline) ||
		ClientLeft(ctx, err) && (accesslog.ClientEnded(ctx) || accesslog.EndedByReadDeadline(ctx))
}

func cancelRequested(err error) bool {
	state := ReadSQLState(err)
	return state.Is(pgerrcode.QueryCanceled) && state.PgError().Message == "canceling statement due to user request"
}

func TextNamesSQLState(text string, codes ...string) bool { return sqlstate.InText(text, codes...) }
