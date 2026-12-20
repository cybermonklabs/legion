package sessionanswers

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Position is where an answers read took up to in the event log.
type Position struct {
	ID        int64
	CreatedAt time.Time
	Unsettled time.Time
}

// Change is what an after read answers.
type Change struct {
	Changed []model.SessionAnswer
	Removed []model.SessionAnswerRef
	Next    Position
}

// ErrCursorStale is a cursor the event log no longer holds.
var ErrCursorStale = errors.New("the answers cursor names a place the event log no longer holds")

// Cursor is the position's cursor.
func (p Position) Cursor() string { return "" }

// ParseCursor reads a cursor.
func ParseCursor(string) (Position, error) { return Position{}, errors.New("not read") }

// PositionAt is the position at horizon.
func PositionAt(context.Context, *store.Pool, int64) (Position, error) { return Position{}, nil }

// Changes is the after read.
func Changes(context.Context, *store.Pool, string, Position, int64, time.Time, bool) (Change, error) {
	return Change{}, nil
}
