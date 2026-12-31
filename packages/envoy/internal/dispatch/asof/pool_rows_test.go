package asof_test

import (
	"cmp"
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
// configuration of, each under its name in store.PoolTable, and a pool of that table with no row
// fails the test. Two entries of the table have none, since store.Pool hands out no connection of
// theirs: the health retirement allowance and the HNSW freeze's own connection. Two events stand in
// the log, one of them at the cut. The shared pool, the outbox's, the display tree fill's and the
// delivery relay's count one. Every other pool gives no connection, and a listener is refused before
// its dial, which a cancelled context would fail another way. With no cut each serves: it counts two
// events, or, for the pools that hand no connection to their caller, the health probe reads the
// newest migration and a GitHub lane holds its slot's one advisory lock.
func TestEveryPoolRowAtACut(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedTheCut(t, database)
	pool := database.Pool
	atCut := asof.WithCut(t.Context(), mustCut(t, "2026-11-10T00:00:00Z"))
	if err := pool.OpenRelay(); err != nil {
		t.Fatalf("open the relay's pool: %v", err)
	}
	var migrated int
	if err := pool.QueryRow(t.Context(), "select max(version) from schema_migrations").Scan(&migrated); err != nil {
		t.Fatalf("read the newest migration: %v", err)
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
		return func(ctx context.Context) (n int, err error) {
			release, err := pool.TakeGraphQLSlot(ctx, 1, bulk)
			if err != nil {
				return 0, err
			}
			defer release()
			err = pool.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and granted
				and database = (select oid from pg_database where datname = current_database())`).Scan(&n)
			return n, err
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

	rows := map[string]struct {
		count   counterAt
		refusal string
		serves  int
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
		"event wakes":       {refusal: "Acquire from the event wakes pool", count: counting(t, pool.EventWakes)},
		"lease":             {refusal: "Acquire from the lease pool", count: counting(t, lease.Pool)},
		"registry":          {refusal: "Acquire from the registry pool", count: counting(t, registry)},
		"health": {serves: migrated, refusal: "Acquire from the health pool", count: func(ctx context.Context) (int, error) {
			return pool.HealthyWithin(ctx, testwait.Margin())
		}},
		"background index builds":    {refusal: "Acquire from the background index builds pool", count: counting(t, pool.IndexBuilds)},
		"GitHub bulk GraphQL":        {serves: 1, refusal: "Acquire from the GitHub bulk GraphQL pool", count: graphQL(true)},
		"GitHub targeted GraphQL":    {serves: 1, refusal: "Acquire from the GitHub targeted GraphQL pool", count: graphQL(false)},
		"listener: hub":              {refusal: "Dedicated", count: listener(store.ListenerApplicationPrefix + "cut")},
		"listener: room-sync sender": {refusal: "Dedicated", count: listener(store.RoomSyncSenderApplicationPrefix + "cut")},
		"listener: event relay":      {refusal: "Dedicated", count: listener(store.RelayListenerApplicationName)},
		"listener: outbox LISTEN":    {refusal: "Dedicated", count: listener(store.OutboxListenerApplicationName)},
	}
	for _, listed := range store.PoolTable() {
		if _, held := rows[listed.Name]; !held && listed.Name != "health retirement" && listed.Name != "HNSW freeze" {
			t.Errorf("the pool table's %q has no row, so nothing shows that it binds or refuses a read at the cut", listed.Name)
		}
	}
	for name, row := range rows {
		t.Run(name, func(t *testing.T) {
			present := func(when string) {
				if n, err := row.count(t.Context()); err != nil || n != cmp.Or(row.serves, 2) {
					t.Errorf("%s the pool answers %d, %v; want %d", when, n, err, cmp.Or(row.serves, 2))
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

const countEvents = "select count(*) from events"

func seedTheCut(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into events (seq, type, actor, payload, notify, created_at) values
			(0, 'asof.at_the_cut', '{"kind":"user","id":"alice"}', '{}', false, '2026-11-10T00:00:00Z'),
			(0, 'asof.after_the_cut', '{"kind":"user","id":"alice"}', '{}', false, '2026-11-10T00:00:00.000001Z')
	`); err != nil {
		t.Fatalf("seed the events: %v", err)
	}
}
