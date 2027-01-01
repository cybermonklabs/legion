package store

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/pgdsn"
)

// MigrationRunLockKey is the shared session advisory key a migration run holds on its own
// connection through every retry pause. A BM25 build reads it before each statement, so it does
// not start between two attempts of a run. Its session ends after 60 idle seconds; a live run
// renews it every 20 seconds. The key ends with the session, not a stored row.
const MigrationRunLockKey int64 = 0x4d49475241544553

type migrationRunGuard struct {
	store *Store
	mu    sync.Mutex
	conn  *pgx.Conn
	stop  context.CancelFunc
	done  chan struct{}
}

type migrationRunGuardKey struct{}

const migrationRunKeyRenewal = 20 * time.Second

func (s *Store) guardMigrationRun(ctx context.Context) (context.Context, func()) {
	return s.guardMigrationRunOn(ctx, clock.Real())
}

func (s *Store) guardMigrationRunOn(ctx context.Context, c clock.Clock) (context.Context, func()) {
	guard := &migrationRunGuard{store: s, done: make(chan struct{})}
	renewing, cancel := context.WithCancel(ctx)
	guard.stop = cancel
	guard.ensure(ctx)
	go func() {
		defer close(guard.done)
		for c.Sleep(renewing, migrationRunKeyRenewal) == nil {
			guard.ensure(renewing)
		}
	}()
	return context.WithValue(ctx, migrationRunGuardKey{}, guard), guard.close
}

func ensureMigrationRunKey(ctx context.Context) {
	if guard, ok := ctx.Value(migrationRunGuardKey{}).(*migrationRunGuard); ok {
		guard.ensure(ctx)
	}
}

func (g *migrationRunGuard) ensure(ctx context.Context) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	bounded, cancel := context.WithTimeout(ctx, g.store.lockTimeout())
	defer cancel()
	if g.conn != nil {
		if err := g.conn.Ping(bounded); err == nil {
			return
		}
		g.closeConn()
	}
	config := g.store.Pool.Config()
	connection := config.ConnConfig.Copy()
	pgdsn.SetRuntimeParam(connection.RuntimeParams, "idle_session_timeout", "60s")
	if config.BeforeConnect != nil {
		if err := config.BeforeConnect(bounded, connection); err != nil {
			g.warn(err)
			return
		}
	}
	conn, err := pgx.ConnectConfig(bounded, connection)
	if err != nil {
		g.warn(err)
		return
	}
	g.conn = conn
	if _, err := conn.Exec(bounded, `select pg_advisory_lock_shared($1::bigint)`, MigrationRunLockKey); err != nil {
		g.closeConn()
		g.warn(err)
	}
}

func (g *migrationRunGuard) warn(err error) {
	slog.Warn("dispatch: could not hold the migration run's key; migrations continue and a bm25 build may start before the next attempt", "error", err)
}

func (g *migrationRunGuard) closeConn() {
	if g.conn == nil {
		return
	}
	closing, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = g.conn.Close(closing)
	g.conn = nil
}

func (g *migrationRunGuard) close() {
	g.stop()
	<-g.done
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.conn != nil && !g.conn.IsClosed() {
		closing, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := g.conn.Exec(closing, `select pg_advisory_unlock_shared($1::bigint)`, MigrationRunLockKey)
		cancel()
		if err != nil {
			slog.Warn("dispatch: could not free the migration run's key; no bm25 build starts until its session ends", "error", err)
		}
	}
	g.closeConn()
}
