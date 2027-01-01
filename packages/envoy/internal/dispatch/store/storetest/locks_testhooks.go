//go:build testhooks

package storetest

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// HoldInTurn begins a write of database's own process that has the turn of owner, so each other write
// of owner in that process waits in memory. release ends the write, and the end of the test does so
// where the test has not.
func HoldInTurn(t testing.TB, database *store.Store, owner store.Owner) (release func()) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error { return store.LockOwner(ctx, tx, owner) })
	if err != nil {
		t.Fatalf("hold the turn of %s: %v", owner.LockKey(), err)
	}
	release = sync.OnceFunc(func() {
		if err := holder.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("end the write that holds the turn of %s: %v", owner.LockKey(), err)
		}
	})
	testcleanup.Add(t, release)
	return release
}

// AwaitWriterInMemory waits until a write of database's own process waits for its turn with no
// connection (store.Pool.BeginInTurn), or until it answers.
func AwaitWriterInMemory[T any](t testing.TB, database *store.Store, what string, answered <-chan T) (answer T, early bool) {
	t.Helper()
	type seen struct {
		answer  T
		early   bool
		waiting int
	}
	got := testwait.Until(t, what+" to wait for its turn in memory, or to answer (the writers in memory last read)", func() (seen, bool) {
		select {
		case early := <-answered:
			return seen{answer: early, early: true}, true
		default:
		}
		waiting := database.Pool.WritersInMemoryForTest()
		return seen{waiting: waiting}, waiting > 0
	})
	return got.answer, got.early
}
