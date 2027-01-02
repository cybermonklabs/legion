//go:build testhooks

package store

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

var shortWaits = connwait.Bounds{First: 50 * time.Millisecond, Later: 100 * time.Millisecond}

func openShortWaits(t *testing.T, conns int32) *Store {
	t.Helper()
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = conns, 0, 0
		config.ConnConfig.Tracer = withArgumentRelease(withRequestTime(config.ConnConfig.Tracer, requestTimer{bounds: &shortWaits}))
	})
	if _, err := database.Pool.Exec(context.Background(), `create table waited (id int primary key deferrable initially deferred)`); err != nil {
		t.Fatalf("make the table that requests write: %v", err)
	}
	return database
}

func holdEveryConnection(t *testing.T, pool *pgxpool.Pool) (release func()) {
	t.Helper()
	var held []*pgxpool.Conn
	for range pool.Config().MaxConns {
		conn, err := pool.Acquire(context.Background())
		if err != nil {
			t.Fatalf("hold the pool's connections: %v", err)
		}
		held = append(held, conn)
	}
	return func() {
		for _, conn := range held {
			ReleaseAsNew(context.Background(), conn)
		}
		held = nil
	}
}

func readOne(ctx context.Context, pool *Pool) error {
	var one int
	return pool.QueryRow(ctx, `select 1`).Scan(&one)
}

func lineOf(t *testing.T, handle func(ctx context.Context)) string {
	t.Helper()
	var logged logtest.Buffer
	aborttest.HandleOn(t.Context(), slog.New(slog.NewTextHandler(&logged, nil)), handle)
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 1 {
		t.Fatalf("the request wrote %d access-log lines, want one:\n%s", len(lines), logged.String())
	}
	return lines[0]
}

func wantLongestWait(t *testing.T, line, field string, bound time.Duration) {
	t.Helper()
	for _, kind := range []string{"db_first_wait_ms", "db_later_wait_ms", "db_wait_after_commit_ms"} {
		read, err := strconv.ParseInt("0"+accesslogtest.Field(line, kind), 10, 64)
		if err != nil {
			t.Fatalf("%s of %s: %v", kind, line, err)
		}
		if passed := read >= bound.Milliseconds(); passed != (kind == field) {
			t.Errorf("%s = %d, want it at %d or more: %t\n%s", kind, read, bound.Milliseconds(), kind == field, line)
		}
	}
}

func TestARequestIsRefusedAConnectionByWhatItHasDone(t *testing.T) {
	t.Parallel()
	database := openShortWaits(t, 1)
	pool := database.Pool
	inTransaction := func(ctx context.Context, sql string) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, sql); err != nil {
			return errors.Join(err, tx.Rollback(ctx))
		}
		return tx.Commit(ctx)
	}
	longWait := shortWaits.First + shortWaits.Later
	refused, later := connwait.RefusedError{}, connwait.RefusedError{Later: true}
	for _, row := range []struct {
		name string
		ctx  func(context.Context) context.Context
		done func(context.Context) error
		want *connwait.RefusedError
	}{
		{name: "nothing", want: &refused},
		{name: "a read", done: func(ctx context.Context) error { return readOne(ctx, pool) }, want: &later},
		{name: "a transaction that only read", done: func(ctx context.Context) error { return inTransaction(ctx, `select 1`) }, want: &later},
		{name: "a transaction that wrote", done: func(ctx context.Context) error { return inTransaction(ctx, `insert into waited values (1)`) }},
		{name: "a transaction whose commit the database refused", done: func(ctx context.Context) error {
			if err := inTransaction(ctx, `insert into waited values (2), (2)`); err == nil {
				return errors.New("two rows of one id committed")
			}
			return nil
		}, want: &later},
		{name: "a write that it rolled back", done: func(ctx context.Context) error {
			tx, err := pool.Begin(ctx)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `insert into waited values (3)`)
			return errors.Join(err, tx.Rollback(ctx))
		}, want: &later},
		{name: "a write sent by QueryRow", done: func(ctx context.Context) error {
			var id int
			return pool.QueryRow(ctx, `insert into waited values (4) returning id`).Scan(&id)
		}},
		{name: "a write sent alone that failed", done: func(ctx context.Context) error {
			if _, err := pool.Exec(ctx, `insert into waited values (5), (5)`); err == nil {
				return errors.New("two rows of one id stood")
			}
			return nil
		}, want: &later},
		{name: "a batch that wrote", done: func(ctx context.Context) error {
			batch := &pgx.Batch{}
			batch.Queue(`select 1`)
			batch.Queue(`insert into waited values (6)`)
			return pool.SendBatch(ctx, batch).Close()
		}},
		{name: "a copy", done: func(ctx context.Context) error {
			conn, err := pool.Acquire(ctx)
			if err != nil {
				return err
			}
			defer conn.Release()
			_, err = conn.CopyFrom(ctx, pgx.Identifier{"waited"}, []string{"id"}, pgx.CopyFromRows([][]any{{7}}))
			return err
		}},
		{name: "a transaction aside from its own work", done: func(ctx context.Context) error {
			tx, err := pool.Begin(AsideFromRequest(ctx))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into waited values (8)`); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}, want: &later},
		{name: "a write sent alone aside from its own work", done: func(ctx context.Context) error {
			_, err := pool.Exec(AsideFromRequest(ctx), `insert into waited values (9)`)
			return err
		}, want: &later},
		{name: "its key's claim", done: func(ctx context.Context) error {
			_, err := pool.Exec(ctx, `delete from request_keys where login = 'nobody'`)
			return err
		}, want: &later},
		{name: "nothing, on a context of no request", ctx: func(context.Context) context.Context { return context.Background() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			waited, bound := "db_wait_after_commit_ms", shortWaits.Later
			switch {
			case row.ctx != nil:
				waited = ""
			case row.want == nil:
			case row.want.Later:
				waited = "db_later_wait_ms"
			default:
				waited, bound = "db_first_wait_ms", shortWaits.First
			}
			line := lineOf(t, func(ctx context.Context) {
				if row.done != nil {
					if err := row.done(ctx); err != nil {
						t.Fatalf("do what the request does before its wait: %v", err)
					}
				}
				if row.ctx != nil {
					ctx = row.ctx(ctx)
				}
				release := holdEveryConnection(t, pool.pool)
				defer release()
				began, answered := time.Now(), make(chan error, 1)
				go func() { answered <- readOne(ctx, pool) }()
				if row.want == nil {
					testwait.Pause(longWait)
					release()
					if err := testwait.Receive(t, "the read that must not be refused", answered); err != nil {
						t.Errorf("a wait of %s ended with %v, want its connection", longWait, err)
					}
					return
				}
				err := testwait.Receive(t, "the refusal", answered)
				took := time.Since(began)
				got, ok := connwait.Refused(err)
				if !ok || *got != *row.want {
					t.Fatalf("the wait ended after %s with %v, want %+v", took, err, *row.want)
				}
				if took < bound {
					t.Errorf("the wait was refused after %s, before its bound of %s", took, bound)
				}
			})
			wantLongestWait(t, line, waited, bound)
		})
	}
}

func TestOnlyThePoolsThatRequestsShareRefuseAWait(t *testing.T) {
	t.Parallel()
	pool := openShortWaits(t, 2).Pool
	openEveryPool(t, pool)
	if _, err := OpenRequestPoolForTest(t.Context(), pool); err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	bounded := map[string]bool{"requests": true, "request-role": true, "horizon": true}
	for _, name := range []string{"requests", "request-role", "horizon", "live", "rooms", "room-appends", "document-checks", "health"} {
		t.Run(name, func(t *testing.T) {
			held := pooledByName(t, pool, name)
			release := holdEveryConnection(t, held)
			defer release()
			aborttest.Handle(t.Context(), func(ctx context.Context) {
				waiting, stop := context.WithTimeout(ctx, 4*shortWaits.First)
				defer stop()
				conn, err := held.Acquire(waiting)
				if err == nil {
					conn.Release()
					t.Fatal("a full pool gave a connection")
				}
				if _, refused := connwait.Refused(err); refused != bounded[name] {
					t.Errorf("a wait on the pool ended with %v; it is refused: %t, want %t", err, refused, bounded[name])
				}
			})
		})
	}
}

func TestAReadBesideARefusedOneKeepsItsConnection(t *testing.T) {
	t.Parallel()
	database := openShortWaits(t, 1)
	pool := database.Pool
	before := snapshotBackendPID(t, pool)
	aborttest.Handle(t.Context(), func(ctx context.Context) {
		began := make(chan struct{})
		err := poolguard.ReadSideBySide(ctx,
			func(ctx context.Context) error {
				return pool.pool.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
					close(began)
					_, err := conn.Exec(ctx, `select pg_sleep(30)`)
					return err
				})
			},
			func(ctx context.Context) error {
				testwait.Receive[struct{}](t, "the read beside it to hold the pool's one connection", began)
				return readOne(ctx, pool)
			})
		if refused, ok := connwait.Refused(err); !ok || !refused.Later {
			t.Errorf("two reads on one connection ended with %v, want the refusal of a later wait", err)
		}
	})
	if after := snapshotBackendPID(t, pool); after != before {
		t.Errorf("the next read runs on backend %d, want the backend %d of the read that the refusal ended", after, before)
	}
}
