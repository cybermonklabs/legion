package asof_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type counterAt func(context.Context) (int, error)

const served = 2

func counting[P interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}](t *testing.T, open func() (P, error)) counterAt {
	return func(ctx context.Context) (n int, err error) {
		opened, err := open()
		if err != nil {
			t.Fatalf("open the pool: %v", err)
		}
		err = opened.QueryRow(ctx, countEvents).Scan(&n)
		return n, err
	}
}

// A pool that answered a read at the cut with the present would do so in silence, so each binds it or
// refuses it. The rows are the pools and the listeners that store.Pool opens or gives the
// configuration of. Two events stand in the log, one of them at the cut. The shared pool, the
// outbox's, the display tree fill's and the delivery relay's count one. Every other pool gives no
// connection, and a listener is refused before its dial, which a cancelled context would fail
// another way. With no cut each serves: it counts two events, or, for the health probe and the
// GitHub lanes, which hand no connection to their caller, answers without an error.
func TestEveryPoolRowAtACut(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedTheCut(t, database)
	pool := database.Pool
	atCut := asof.WithCut(t.Context(), mustCut(t, "2026-11-10T00:00:00Z"))
	if err := pool.OpenRelay(); err != nil {
		t.Fatalf("open the relay's pool: %v", err)
	}

	listener := func(application string) counterAt {
		return func(ctx context.Context) (n int, err error) {
			conn, err := pool.Dedicated(ctx, application)
			if err != nil {
				return 0, err
			}
			defer func() { _ = conn.Close(context.Background()) }()
			err = conn.QueryRow(ctx, countEvents).Scan(&n)
			return n, err
		}
	}
	graphQL := func(bulk bool) counterAt {
		return func(ctx context.Context) (int, error) {
			release, err := pool.TakeGraphQLSlot(ctx, 1, bulk)
			if err != nil {
				return 0, err
			}
			release()
			return served, nil
		}
	}
	leases, err := pool.Leases()
	if err != nil {
		t.Fatalf("open the leases: %v", err)
	}
	lease, err := leases.For("the cut's test")
	if err != nil {
		t.Fatalf("reserve a lease connection: %v", err)
	}
	registry := func() (*pgxpool.Pool, error) {
		config, err := pool.RegistryConfig()
		if err != nil {
			return nil, err
		}
		opened, err := pgxpool.NewWithConfig(context.Background(), config)
		if err == nil {
			t.Cleanup(opened.Close)
		}
		return opened, err
	}

	for name, row := range map[string]struct {
		count   counterAt
		refusal string
	}{
		"shared": {count: counting(t, func() (*store.Pool, error) { return pool, nil })},
		"outbox": {count: counting(t, pool.Outbox)},
		"delivery relay": {count: func(ctx context.Context) (n int, err error) {
			tx, err := pool.BeginTx(store.OnRelayPool(ctx), pgx.TxOptions{})
			if err != nil {
				return 0, err
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			err = tx.QueryRow(ctx, countEvents).Scan(&n)
			return n, err
		}},
		"display tree fill": {count: counting(t, pool.TextTrees)},
		"rooms":             {refusal: "Acquire from the rooms pool", count: counting(t, pool.Rooms)},
		"document checks":   {refusal: "Acquire from the document checks pool", count: counting(t, pool.DocumentChecks)},
		"room appends":      {refusal: "Acquire from the room appends pool", count: counting(t, pool.RoomAppends)},
		"compaction":        {refusal: "Acquire from the compaction pool", count: counting(t, pool.Compaction)},
		"event horizon":     {refusal: "Acquire from the event horizon pool", count: counting(t, pool.Horizon)},
		"lease":             {refusal: "Acquire from the lease pool", count: counting(t, lease.Pool)},
		"registry":          {refusal: "Acquire from the registry pool", count: counting(t, registry)},
		"health": {refusal: "Acquire from the health pool", count: func(ctx context.Context) (int, error) {
			return served, pool.PingHealthWithin(ctx, testwait.Margin())
		}},
		"GitHub bulk GraphQL":        {refusal: "Acquire from the GitHub bulk GraphQL pool", count: graphQL(true)},
		"GitHub targeted GraphQL":    {refusal: "Acquire from the GitHub targeted GraphQL pool", count: graphQL(false)},
		"listener: hub":              {refusal: "Dedicated", count: listener(store.ListenerApplicationPrefix + "cut")},
		"listener: room-sync sender": {refusal: "Dedicated", count: listener(store.RoomSyncSenderApplicationPrefix + "cut")},
		"listener: event relay":      {refusal: "Dedicated", count: listener(store.RelayListenerApplicationName)},
		"listener: delivery hub":     {refusal: "Dedicated", count: listener(store.DeliveryHubListenerApplicationName)},
		"listener: outbox LISTEN":    {refusal: "Dedicated", count: listener(store.OutboxListenerApplicationName)},
	} {
		t.Run(name, func(t *testing.T) {
			present := func(when string) {
				if n, err := row.count(t.Context()); err != nil || n != served {
					t.Errorf("%s the pool counts %d events, %v; want 2", when, n, err)
				}
			}
			present("with no cut")
			asked := atCut
			if row.refusal == "Dedicated" {
				cancelled, cancel := context.WithCancel(atCut)
				cancel()
				asked = cancelled
			}
			switch n, err := row.count(asked); {
			case row.refusal == "" && (err != nil || n != 1):
				t.Errorf("at the cut the pool counts %d events, %v; want the cut's 1", n, err)
			case row.refusal != "" && !refusedAtCut(err, row.refusal):
				t.Errorf("at the cut the pool counts %d events, %v; want the refusal of %q", n, err, row.refusal)
			}
			present("after the read at the cut")
		})
	}
}
