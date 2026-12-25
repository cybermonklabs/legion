// Package aborttest runs a statement as a request of the server runs it and reads what an abort
// of that request left in Postgres, for the tests of the server's rule on a request its client
// ends (store's request-abort handler) in store, docs and api. It imports nothing of store, so
// store's own tests take it too.
package aborttest

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Request is a request Serve runs, whose client the test ends with End.
type Request struct {
	endClient context.CancelFunc
	ended     time.Time
	answered  chan error
	served    chan struct{}
}

// Serve runs handle under a request's context, in a handler accesslog serves, so the store reads
// it as a request's statements: accesslog.ClientEnded holds once End ends the request's client.
func Serve(t testing.TB, handle func(ctx context.Context) error) *Request {
	t.Helper()
	client, endClient := context.WithCancel(context.Background())
	testcleanup.Add(t, endClient)
	request := &Request{endClient: endClient, answered: make(chan error, 1), served: make(chan struct{})}
	handler := accesslog.HandlerOn("/abort", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		request.answered <- handle(r.Context())
	}), nil, slog.New(slog.DiscardHandler), nil)
	go func() {
		defer close(request.served)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(client, http.MethodGet, "/abort", nil))
	}()
	return request
}

// End ends the request's client, as a client that closes its connection does.
func (r *Request) End() {
	r.ended = time.Now()
	r.endClient()
}

// Ended is when End ended the request's client.
func (r *Request) Ended() time.Time { return r.ended }

// Answer waits for handle's answer and for the request's handler to return.
func (r *Request) Answer(t testing.TB, what string) error {
	t.Helper()
	err := testwait.Receive(t, what+" to answer", r.answered)
	testwait.Receive(t, what+"'s handler to return", r.served)
	return err
}

// AnsweredEarly takes handle's answer where it has come, for a wait that must fail once the
// request answers before the fact it waits for.
func (r *Request) AnsweredEarly() (bool, error) {
	select {
	case err := <-r.answered:
		return true, err
	default:
		return false, nil
	}
}

// Querier reads Postgres: a store.Pool, a pgxpool.Pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// AdvisoryLockHolders lists the backends of the current database, other than the one it reads
// on, that hold a granted advisory lock.
func AdvisoryLockHolders(t testing.TB, q Querier) []uint32 {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select pid from pg_locks
		where locktype = 'advisory' and granted and pid <> pg_backend_pid()
			and database = (select oid from pg_database where datname = current_database())
		order by pid`)
	if err != nil {
		t.Fatalf("read the advisory locks held: %v", err)
	}
	holders, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		t.Fatalf("read the advisory locks held: %v", err)
	}
	return holders
}

// Idler is a pool whose idle connections KeptLockHolders reads: a store.Pool or a pgxpool.Pool.
type Idler interface {
	AcquireAllIdle(ctx context.Context) []*pgxpool.Conn
}

// KeptLockHolders lists the backends of the idle connections pool keeps, which its next acquires
// hand out, that hold a granted advisory lock (AdvisoryLockHolders, read on q).
func KeptLockHolders(t testing.TB, pool Idler, q Querier) []uint32 {
	t.Helper()
	var kept []uint32
	for _, conn := range pool.AcquireAllIdle(context.Background()) {
		kept = append(kept, conn.Conn().PgConn().PID())
		conn.Release()
	}
	return slices.DeleteFunc(AdvisoryLockHolders(t, q), func(holder uint32) bool { return !slices.Contains(kept, holder) })
}

// Execer runs a statement: a store.Pool, a pgxpool.Pool or a transaction.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// ShadowLocks creates the schema lockshadow, whose pg_advisory_lock(bigint), and
// pg_try_advisory_lock(bigint) where it gets the lock, take the real lock and then sleep 30 s, so a
// lock statement of a pool that ShadowedLocks configures still runs once the database has granted
// its lock.
func ShadowLocks(t testing.TB, q Execer) {
	t.Helper()
	if _, err := q.Exec(context.Background(), `
		create schema lockshadow;
		create function lockshadow.pg_advisory_lock(key bigint) returns void language plpgsql as $$
		begin
			perform pg_catalog.pg_advisory_lock(key);
			perform pg_catalog.pg_sleep(30);
		end
		$$;
		create function lockshadow.pg_try_advisory_lock(key bigint) returns boolean language plpgsql as $$
		begin
			if not pg_catalog.pg_try_advisory_lock(key) then
				return false;
			end if;
			perform pg_catalog.pg_sleep(30);
			return true;
		end
		$$
	`); err != nil {
		t.Fatalf("create the lock functions that hold their statement once the lock is granted: %v", err)
	}
}

// HoldFinishingLocks holds shadow lock statements until the returned function releases their gate.
// Shadow unlocks then wait for a cancel, so a late cancel can interrupt an unsafe release.
func HoldFinishingLocks(t testing.TB, q interface {
	Execer
	Begin(context.Context) (pgx.Tx, error)
}) func() {
	t.Helper()
	ctx := context.Background()
	gate, err := q.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock statement's gate: %v", err)
	}
	t.Cleanup(func() { _ = gate.Rollback(ctx) })
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(7287001::bigint)`); err != nil {
		t.Fatalf("hold the lock statement's gate: %v", err)
	}
	if _, err := q.Exec(ctx, `
		create schema if not exists lockshadow;
		create or replace function lockshadow.pg_advisory_lock(key bigint) returns void language plpgsql as $$
		begin
			perform pg_catalog.pg_advisory_lock(key);
			perform pg_catalog.pg_advisory_xact_lock(7287001::bigint);
		end
		$$;
		create or replace function lockshadow.pg_try_advisory_lock(key bigint) returns boolean language plpgsql as $$
		begin
			if not pg_catalog.pg_try_advisory_lock(key) then
				return false;
			end if;
			perform pg_catalog.pg_advisory_xact_lock(7287001::bigint);
			return true;
		end
		$$;
		create or replace function lockshadow.pg_advisory_unlock(key bigint) returns boolean language plpgsql as $$
		begin
			perform pg_catalog.pg_sleep(30);
			return pg_catalog.pg_advisory_unlock(key);
		end
		$$
	`); err != nil {
		t.Fatalf("create the gated locks and slow unlock: %v", err)
	}
	return func() {
		if err := gate.Rollback(ctx); err != nil {
			t.Fatalf("release the lock statement's gate: %v", err)
		}
	}
}

// ForwardDuringRelease delivers a held cancel once its backend runs the release SQL or has closed.
func ForwardDuringRelease(t testing.TB, q Querier, proxy *CancelProxy, cancel HeldCancel, statement string) {
	t.Helper()
	testwait.Until(t, "the aborted backend to close or run its release statement", func() (bool, bool) {
		rows, err := q.Query(context.Background(), `
			select state = 'active' and strpos(query, $2) > 0
			from pg_stat_activity where datname = current_database() and pid = $1`, cancel.PID, statement)
		if err != nil {
			t.Fatalf("read the aborted backend's release: %v", err)
		}
		active, err := pgx.CollectRows(rows, pgx.RowTo[bool])
		if err != nil {
			t.Fatalf("read the aborted backend's release: %v", err)
		}
		ready := len(active) == 0 || active[0]
		return ready, ready
	})
	proxy.Forward(t, cancel)
}

// RequireBackendGone waits until PostgreSQL has removed a closed session and all its locks.
func RequireBackendGone(t testing.TB, q Querier, backend uint32) {
	t.Helper()
	testwait.Until(t, "the aborted session and its locks to disappear", func() (int, bool) {
		rows, err := q.Query(context.Background(), `
			select pid from pg_stat_activity where datname = current_database() and pid = $1
			union all
			select pid from pg_locks where pid = $1`, backend)
		if err != nil {
			t.Fatalf("read the aborted session and its locks: %v", err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the aborted session and its locks: %v", err)
		}
		return len(pids), len(pids) == 0
	})
}

// ShadowedLocks starts each connection of config's pool with search_path public, lockshadow,
// pg_catalog, so an unqualified pg_advisory_lock or pg_try_advisory_lock calls lockshadow's
// (ShadowLocks), while current_schema() stays public, which the store refuses to run without.
func ShadowedLocks(config *pgxpool.Config) {
	config.ConnConfig.RuntimeParams["search_path"] = "public, lockshadow, pg_catalog"
}
