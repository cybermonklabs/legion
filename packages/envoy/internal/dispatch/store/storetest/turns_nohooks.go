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

const countedWithTesthooks = "the count of the writers that wait in memory is built with the tag testhooks"

// WritersInMemory skips t: only a build with testhooks counts the writers that wait in memory.
func WritersInMemory(t testing.TB, _ *store.Pool) int {
	t.Helper()
	t.Skip(countedWithTesthooks)
	return 0
}

// RequireWaitWithoutConnection skips t: only a build with testhooks counts the writers that wait in memory.
func RequireWaitWithoutConnection(t testing.TB, _ *store.Store, _ store.Owner, _ string, _ func(ctx context.Context) error) {
	t.Helper()
	t.Skip(countedWithTesthooks)
}
