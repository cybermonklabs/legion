package store

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

var shortWaits = connwait.Bounds{First: 100 * time.Millisecond, Later: 400 * time.Millisecond}

func openShortWaits(t *testing.T, conns int32) *Store {
	t.Helper()
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = conns, 0, 0
		config.ConnConfig.Tracer = withArgumentRelease(withRequestTime(config.ConnConfig.Tracer, &shortWaits))
	})
	if _, err := database.Pool.Exec(context.Background(), `create table waited (id int primary key deferrable initially deferred)`); err != nil {
		t.Fatalf("make the table that requests write: %v", err)
	}
	return database
}

func asRequest(t *testing.T, handle func(ctx context.Context)) {
	t.Helper()
	accesslog.HandlerOn("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { handle(r.Context()) }), nil, nil, nil).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/r", nil))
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
			conn.Release()
		}
		held = nil
	}
}

func readOne(ctx context.Context, pool *Pool) error {
	var one int
	return pool.QueryRow(ctx, `select 1`).Scan(&one)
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
		{name: "nothing, detached from its line", ctx: accesslog.Detached},
	} {
		t.Run(row.name, func(t *testing.T) {
			asRequest(t, func(ctx context.Context) {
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
					testwait.Pause(2 * shortWaits.Later)
					release()
					if err := testwait.Receive(t, "the read that must not be refused", answered); err != nil {
						t.Errorf("a wait of %s ended with %v, want its connection", 2*shortWaits.Later, err)
					}
					return
				}
				err := testwait.Receive(t, "the refusal", answered)
				took := time.Since(began)
				got, ok := connwait.Refused(err)
				if !ok || *got != *row.want {
					t.Fatalf("the wait ended after %s with %v, want %+v", took, err, *row.want)
				}
				bound := shortWaits.First
				if row.want.Later {
					bound = shortWaits.Later
				}
				if took < bound {
					t.Errorf("the wait was refused after %s, before its bound of %s", took, bound)
				}
			})
		})
	}
}

func TestOnlyThePoolsThatRequestsShareRefuseAWait(t *testing.T) {
	t.Parallel()
	pool := openShortWaits(t, 2).Pool
	openEveryPool(t, pool)
	bounded := map[string]bool{"requests": true, "horizon": true}
	for _, name := range []string{"requests", "horizon", "rooms", "room-appends", "document-checks", "health"} {
		t.Run(name, func(t *testing.T) {
			held := pooledByName(t, pool, name)
			release := holdEveryConnection(t, held)
			defer release()
			asRequest(t, func(ctx context.Context) {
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
	asRequest(t, func(ctx context.Context) {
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
