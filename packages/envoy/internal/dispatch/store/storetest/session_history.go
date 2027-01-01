package storetest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// CompleteSessionHistory records that Dispatch knows every person who ever used each session of
// database, so that a session's one person counts as a reader or a party of what is sent to it.
// The migrations leave that record empty, as in production, and only a test about that person makes it.
func CompleteSessionHistory(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into public.session_history_complete (complete_from) values ('-infinity')`); err != nil {
		t.Fatalf("record the session history as complete: %v", err)
	}
}
