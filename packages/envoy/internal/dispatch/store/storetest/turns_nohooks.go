//go:build !testhooks

package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AnswerAfterWait skips t: only a build with testhooks counts the writers that wait in memory.
func AnswerAfterWait[T any](t testing.TB, _ *store.Store, _ func(ctx context.Context, tx pgx.Tx) error, _ func() T, _ func(other *store.Store) error) (answer T) {
	t.Helper()
	t.Skip("the count of the writers that wait in memory is built with the tag testhooks")
	return answer
}

func watchTurns() {}

// RequireWaitWithoutConnection skips t: only a build with testhooks counts the writers that wait in memory.
func RequireWaitWithoutConnection(t testing.TB, _ *store.Store, _ store.Owner, _ string, _ func(ctx context.Context) error) {
	t.Helper()
	t.Skip("the count of the writers that wait in memory is built with the tag testhooks")
}
