package storetest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// CompleteWindowMembership runs pass, one step of the window membership repair, until the repair
// records its completion.
func CompleteWindowMembership(t testing.TB, database *store.Store, pass func(context.Context) error) {
	t.Helper()
	testwait.Eventually(t, "the window membership repair to record its completion", func() bool {
		if err := pass(t.Context()); err != nil {
			t.Fatalf("run the window membership repair: %v", err)
		}
		var complete bool
		if err := database.Pool.QueryRow(t.Context(), `select completed_at is not null
			from embedding_window_membership_repair where id`).Scan(&complete); err != nil {
			t.Fatalf("read whether the window membership repair is complete: %v", err)
		}
		return complete
	})
}
