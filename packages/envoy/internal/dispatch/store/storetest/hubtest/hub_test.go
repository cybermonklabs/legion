package hubtest

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// Drop ends the hub's connection and holds its redial until the release: a notification sent
// meanwhile reaches no wake, and once released the hub listens again on a new backend and signals
// the wake, the catch-up a loop's missed notification rests on.
//
// Control: with Drop ending no connection, the hub never redials, so Drop's wait for the hub to
// wait on its held dial gives up, and the test fails there.
func TestDropHoldsTheListenerHubsRedialUntilItsRelease(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	hub := New(t, database)
	wake := hub.Wake("hubtest_drop")
	hub.Start()
	testwait.Receive(t, "the wake once its LISTEN stands", wake)
	before := hubBackends(t, database)
	release := hub.Drop()
	if _, err := database.Pool.Exec(testwait.Context(t), `select pg_notify('hubtest_drop', '')`); err != nil {
		t.Fatalf("notify: %v", err)
	}
	select {
	case <-wake:
		t.Fatalf("the wake was signalled while the hub's dial was held")
	default:
	}
	release()
	testwait.Receive(t, "the wake once the hub has listened again", wake)
	after := hubBackends(t, database)
	if len(after) != 1 || len(before) != 1 || after[0] == before[0] {
		t.Fatalf("hub backends before the drop %v and after the release %v, want one each and a new one after", before, after)
	}
}

// hubBackends is the backend pid of each connection of the test's listener hub.
func hubBackends(t *testing.T, database *store.Store) []int32 {
	t.Helper()
	var pids []int32
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select coalesce(array_agg(pid order by pid), '{}') from pg_stat_activity
		where datname = current_database() and application_name = $1`, Application).Scan(&pids); err != nil {
		t.Fatalf("read the hub's backends: %v", err)
	}
	return pids
}
