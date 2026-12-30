package store

import (
	"context"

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

func TextNamesSQLState(text string, codes ...string) bool { return sqlstate.InText(text, codes...) }
