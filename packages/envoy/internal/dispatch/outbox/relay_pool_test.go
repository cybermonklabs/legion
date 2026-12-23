package outbox

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A pool under the relay route (NewRelayRoute), with the relay's pool (RelayPurpose) served
// through it as cmd/dispatch serves it, runs a call of the relay mark (OnRelayPool) on a connection
// of that pool and every other call on its own, and once served that pool warms every one of its
// connections with no relay asking for one, so the first relay of a burst waits for no dial.
func TestTheRelayRouteRunsTheRelaysCallsOnItsOwnPoolWithEveryConnectionOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := storetest.Open(t).Pool.Config()
	config.MaxConns = 2
	shared, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a two-connection shared pool: %v", err)
	}
	route := NewRelayRoute()
	pool := store.NewPool(shared, store.WithDecorator(route.Decorate))
	t.Cleanup(pool.Close)
	relay := store.NewPurposePool(pool, RelayPurpose)
	t.Cleanup(relay.Close)
	if err := route.Serve(relay); err != nil {
		t.Fatalf("serve the relay's pool: %v", err)
	}
	testwait.Until(t, "the relay's pool to hold every connection idle with none asked for", func() (int32, bool) {
		stat := relay.Stat()
		return stat.IdleConns(), stat.IdleConns() == RelayPoolSize && stat.AcquireCount() == 0
	})

	for _, call := range []struct {
		ctx  context.Context
		want bool
	}{{OnRelayPool(ctx), true}, {ctx, false}} {
		var name string
		if err := pool.QueryRow(call.ctx, "select current_setting('application_name')").Scan(&name); err != nil {
			t.Fatalf("read the connection a call ran on: %v", err)
		}
		if onRelay := name == RelayPurpose.ApplicationName; onRelay != call.want {
			t.Errorf("a call marked %t ran on a connection named %q, want the relay pool's (%q) %t", call.want, name, RelayPurpose.ApplicationName, call.want)
		}
	}
}
