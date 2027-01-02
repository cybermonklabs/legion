//go:build testhooks

package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/roles/rolestest"
)

func openLiveTestPools(t *testing.T) (system, request *Pool) {
	t.Helper()
	database := openTestStore(t)
	turnRowSecurityOnForTest(t, database)
	config := database.Pool.Config().Copy()
	config.MaxConns = 2
	shared, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a two-connection shared pool: %v", err)
	}
	system = NewPool(shared)
	t.Cleanup(system.Close)
	if err := system.OpenLive(); err != nil {
		t.Fatalf("open the live pages' pool: %v", err)
	}
	request, err = OpenRequestPool(t.Context(), system, 2)
	if err != nil {
		t.Fatalf("open a two-connection request pool: %v", err)
	}
	return system, request
}

// TestALivePageReadsWhileRequestsHoldEveryConnection: with every connection that a request can use
// held, each form of a live page's read still runs, as the tables' owner and as a viewer, on a
// connection of the live pages' own pool. The control is the same read without the mark, which
// waits until its context ends.
func TestALivePageReadsWhileRequestsHoldEveryConnection(t *testing.T) {
	t.Parallel()
	system, request := openLiveTestPools(t)
	t.Cleanup(holdEveryConnection(t, system.pool))
	t.Cleanup(holdEveryConnection(t, request.pool))
	const servedBy = `select current_setting('application_name') || ' as ' || current_user`
	var owner string
	if err := system.live.Load().QueryRow(t.Context(), `select session_user::text`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	scan := func(row pgx.Row) (name string, err error) { err = row.Scan(&name); return name, err }
	inTransaction := func(ctx context.Context, pool *Pool, options pgx.TxOptions) (string, error) {
		tx, err := pool.BeginTx(ctx, options)
		if err != nil {
			return "", err
		}
		defer RollbackDetached(ctx, tx)
		return scan(tx.QueryRow(ctx, servedBy))
	}
	for _, read := range []struct {
		name string
		send func(context.Context, *Pool) (string, error)
	}{
		{"a row", func(ctx context.Context, pool *Pool) (string, error) { return scan(pool.QueryRow(ctx, servedBy)) }},
		{"rows", func(ctx context.Context, pool *Pool) (string, error) {
			rows, err := pool.Query(ctx, servedBy)
			if err != nil {
				return "", err
			}
			return pgx.CollectExactlyOneRow(rows, pgx.RowTo[string])
		}},
		{"rows described before they run", func(ctx context.Context, pool *Pool) (string, error) {
			rows, err := pool.Query(ctx, servedBy, pgx.QueryExecModeDescribeExec)
			if err != nil {
				return "", err
			}
			return pgx.CollectExactlyOneRow(rows, pgx.RowTo[string])
		}},
		{"a batch", func(ctx context.Context, pool *Pool) (string, error) {
			var batch pgx.Batch
			batch.Queue(servedBy)
			results := pool.SendBatch(ctx, &batch)
			defer func() { _ = results.Close() }()
			return scan(results.QueryRow())
		}},
		{"a transaction", func(ctx context.Context, pool *Pool) (string, error) {
			return inTransaction(ctx, pool, pgx.TxOptions{})
		}},
		{"a snapshot", func(ctx context.Context, pool *Pool) (string, error) {
			return inTransaction(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		}},
	} {
		for _, reader := range []struct {
			name, role string
			pool       *Pool
			as         func(context.Context) context.Context
		}{
			{"the owner", owner, system, func(ctx context.Context) context.Context { return ctx }},
			{"system work on the request pool", owner, request, WithSystemWork},
			{"a viewer", RequestRole, request, func(ctx context.Context) context.Context { return WithViewer(ctx, Viewer{}) }},
		} {
			t.Run(read.name+" of "+reader.name, func(t *testing.T) {
				live, cancel := context.WithTimeout(reader.as(OnLivePool(t.Context())), 10*time.Second)
				defer cancel()
				got, err := read.send(live, reader.pool)
				if want := liveApplicationName + " as " + reader.role; err != nil || got != want {
					t.Errorf("a live page's read was served by %q, %v; want %q", got, err, want)
				}
				plain, cancelPlain := context.WithTimeout(reader.as(t.Context()), 50*time.Millisecond)
				defer cancelPlain()
				if got, err := read.send(plain, reader.pool); err == nil {
					t.Errorf("the same read without the mark was served by %q with every connection of a request held", got)
				}
			})
		}
	}
}

// TestALivePagesConnectionKeepsNoViewer: a viewer's role and settings end with the viewer's read, so
// the next read on the same connection of the live pages' pool runs as the tables' owner.
func TestALivePagesConnectionKeepsNoViewer(t *testing.T) {
	t.Parallel()
	system, request := openLiveTestPools(t)
	live := OnLivePool(t.Context())
	const state = `select pg_backend_pid(), current_user = session_user, coalesce(current_setting('dispatch.viewer_person', true), '')`
	var viewed, owned int
	var asOwner bool
	var person string
	if err := request.QueryRow(WithViewer(live, Viewer{Person: "someone@example.com"}), state).Scan(&viewed, &asOwner, &person); err != nil {
		t.Fatal(err)
	}
	if asOwner || person == "" {
		t.Fatalf("a viewer's read ran as the owner (%t) for the person %q, want the role of requests and the viewer's person", asOwner, person)
	}
	if err := system.QueryRow(live, state).Scan(&owned, &asOwner, &person); err != nil {
		t.Fatal(err)
	}
	if owned != viewed || !asOwner || person != "" {
		t.Errorf("the next read ran on backend %d as the owner (%t) for the person %q, want backend %d, the owner and nobody", owned, asOwner, person, viewed)
	}
}

// TestTheInnermostPoolMarkDecides: a context under both marks sends its statements to the pool that
// was marked last.
func TestTheInnermostPoolMarkDecides(t *testing.T) {
	t.Parallel()
	system, _ := openLiveTestPools(t)
	if err := system.OpenRelay(); err != nil {
		t.Fatal(err)
	}
	database := &Store{Pool: system}
	if got := backendOf(t, database, OnLivePool(OnRelayPool(t.Context()))); got != liveApplicationName {
		t.Errorf("a statement marked for the live pages last ran on %q, want %q", got, liveApplicationName)
	}
	if got := backendOf(t, database, OnRelayPool(OnLivePool(t.Context()))); got != relayApplicationName {
		t.Errorf("a statement marked for the relay last ran on %q, want %q", got, relayApplicationName)
	}
}

// TestALivePoolOpensWhereALiveSocketOrADocumentSocketIsServed: a process that serves neither opens no
// such pool, and its statements stay on its shared pool.
func TestALivePoolOpensWhereALiveSocketOrADocumentSocketIsServed(t *testing.T) {
	t.Parallel()
	for set := roles.Set(1); set <= roles.All; set++ {
		want := 0
		if set.Has(roles.API) || set.Has(roles.Rooms) {
			want = LivePoolSize
		}
		if got := (PoolSizes{}).effective(set)[livePool]; got != want {
			t.Errorf("%s: the live pages' pool holds %d connections, want %d", set, got, want)
		}
	}
	pool := openRolePoolStore(t, testDatabaseURL(t), WithRoles(rolestest.Of(roles.Worker))).Pool
	checkOutsideRoles(t, pool.OpenLive(), poolTable[livePool].Name, rolestest.Of(roles.Worker))
	if got := backendOf(t, &Store{Pool: pool}, OnLivePool(t.Context())); got == liveApplicationName {
		t.Errorf("a worker's statement ran on %q", got)
	}
}
