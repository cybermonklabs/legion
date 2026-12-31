//go:build testhooks

package storetest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
