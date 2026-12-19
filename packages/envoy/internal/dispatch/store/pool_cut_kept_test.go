package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// sentStatements records the SQL of every statement a pool sends on its own (pgx.QueryTracer), so
// a row reads what reached the database rather than what its caller wrote.
type sentStatements struct {
	mu  sync.Mutex
	sql []string
}

func (s *sentStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	s.sql = append(s.sql, data.SQL)
	s.mu.Unlock()
	return ctx
}

func (*sentStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// since is every statement recorded after the first mark of them.
func (s *sentStatements) since(mark int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sql[mark:])
}

// count is how many statements s has recorded.
func (s *sentStatements) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sql)
}

// Under an as-of cut, each pool Pool wraps - the request pool and the background pool here - runs
// a statement the same way: a statement of Query, QueryRow, Exec or SendBatch, and one of a
// transaction Begin opens, reaches the database bound to the cut (asof.Bind: the shadows of the
// tables it names, at the cut's literal, in front of it) and never as its caller wrote it, inside
// a read-only transaction (begin read only); and Acquire and CopyFrom are refused before anything
// is sent (RefusedAtCutError), since a connection handed out sends what nothing binds and a copy
// writes. The statement reads issues, a shadowed table, so Bind changes it.
func TestUnderACutEachWrappedPoolBindsEveryStatementAndRefusesAConnectionOrACopy(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	sent := &sentStatements{}
	// A copy of the migrated template, so the shadowed tables are there, on a request pool of the
	// test's own whose tracer records what it sends.
	config, err := PoolConfig(openMigratedTestStore(t, latestVersion).Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("parse the migrated database's URL: %v", err)
	}
	config.ConnConfig.Tracer = sent
	configurePool(config, RequestsPool, defaultAcquireBound(RequestsPool))
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the traced request pool: %v", err)
	}
	database := &Store{Pool: NewPool(opened)}
	// Close closes the background pool the request pool opens below, with the request pool.
	t.Cleanup(database.Pool.Close)
	background, err := database.Pool.Background()
	if err != nil {
		t.Fatalf("open the background pool: %v", err)
	}
	cut := asof.CutAt(time.Now())

	for _, pool := range []struct {
		name string
		pool *Pool
	}{{RequestsPool, database.Pool}, {BackgroundPool, background}} {
		atCut := asof.WithCut(poolguard.WithTransactionTracking(ctx), cut)
		for _, call := range []struct {
			name string
			run  func(ctx context.Context, sql string) error
		}{
			{"Query", func(ctx context.Context, sql string) error {
				rows, err := pool.pool.Query(ctx, sql)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
				}
				return rows.Err()
			}},
			{"QueryRow", func(ctx context.Context, sql string) error {
				var count int
				return pool.pool.QueryRow(ctx, sql).Scan(&count)
			}},
			{"Exec", func(ctx context.Context, sql string) error {
				_, err := pool.pool.Exec(ctx, sql)
				return err
			}},
			{"SendBatch", func(ctx context.Context, sql string) error {
				batch := &pgx.Batch{}
				batch.Queue(sql)
				results := pool.pool.SendBatch(ctx, batch)
				var count int
				scanErr := results.QueryRow().Scan(&count)
				return errors.Join(scanErr, results.Close())
			}},
			{"Begin", func(ctx context.Context, sql string) error {
				tx, err := pool.pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				var count int
				if err := tx.QueryRow(ctx, sql).Scan(&count); err != nil {
					return err
				}
				return tx.Commit(ctx)
			}},
		} {
			sql := "select count(*) from issues /* " + pool.name + " " + call.name + " at a cut */"
			bound, err := asof.Bind(sql, cut)
			if err != nil || bound == sql {
				t.Fatalf("asof.Bind(%q) = %q, %v: want the statement bound, so the row can tell it from its caller's", sql, bound, err)
			}
			mark := sent.count()
			if err := call.run(atCut, sql); err != nil {
				t.Errorf("%s on the %s pool at a cut: %v", call.name, pool.name, err)
				continue
			}
			statements := sent.since(mark)
			if slices.Contains(statements, sql) || !slices.Contains(statements, bound) {
				t.Errorf("%s on the %s pool at a cut sent %q, want the statement bound to the cut (%q) and never as written", call.name, pool.name, statements, bound)
			}
			if at := slices.Index(statements, bound); at < 1 || !slices.Contains(statements[:at], "begin read only") {
				t.Errorf("%s on the %s pool at a cut sent %q, want the bound statement inside a read-only transaction it began first", call.name, pool.name, statements)
			}
		}

		mark := sent.count()
		var refused *RefusedAtCutError
		conn, err := pool.pool.Acquire(atCut)
		if conn != nil {
			conn.Release()
		}
		if !errors.As(err, &refused) || refused.Method != "Acquire" {
			t.Errorf("Acquire on the %s pool at a cut: %v, want RefusedAtCutError for Acquire", pool.name, err)
		}
		_, err = pool.pool.CopyFrom(atCut, pgx.Identifier{"issues"}, []string{"key"}, pgx.CopyFromRows(nil))
		if !errors.As(err, &refused) || refused.Method != "CopyFrom" {
			t.Errorf("CopyFrom on the %s pool at a cut: %v, want RefusedAtCutError for CopyFrom", pool.name, err)
		}
		if statements := sent.since(mark); len(statements) != 0 {
			t.Errorf("the %s pool's refused Acquire and CopyFrom sent %q, want nothing", pool.name, statements)
		}
		if poolguard.ConnectionHeld(atCut) {
			t.Errorf("the %s pool's calls at a cut left the caller holding a connection", pool.name)
		}
	}
}
