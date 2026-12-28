package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func roomBindingStore(t *testing.T, path string) *store.Store {
	t.Helper()
	database := lockHashStore(t, storetest.Open(t), path == "shadowed")
	if path != "advisory" {
		return database
	}
	if _, err := database.Pool.Exec(t.Context(), `
		create function public.pg_advisory_xact_lock(pg_catalog.int8) returns void
		language sql as $$ select pg_catalog.pg_advisory_xact_lock($1 + 1) $$;
		create function public.pg_advisory_lock(pg_catalog.int8) returns void
		language sql as $$ select pg_catalog.pg_advisory_lock($1 + 1) $$;
		create function public.pg_try_advisory_lock(pg_catalog.int8) returns boolean
		language sql as $$ select pg_catalog.pg_try_advisory_lock($1 + 1) $$;
		create function public.pg_advisory_unlock(pg_catalog.int8) returns boolean
		language sql as $$ select pg_catalog.pg_advisory_unlock($1 + 1) $$
	`); err != nil {
		t.Fatal(err)
	}
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "public,pg_catalog"
	})
	probe, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Rollback(context.Background())
	if _, err := probe.Exec(t.Context(), `select pg_advisory_xact_lock(710001::bigint)`); err != nil {
		t.Fatal(err)
	}
	var shifted bool
	if err := probe.QueryRow(t.Context(), `select exists(select from pg_catalog.pg_locks
		where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory' and granted
			and objsubid = 1 and classid = 0 and objid = 710002)`).Scan(&shifted); err != nil || !shifted {
		t.Fatalf("the advisory contrast shifts the held identity: %t, %v", shifted, err)
	}
	return database
}

func TestRoomLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	t.Run("transaction", func(t *testing.T) {
		storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
			{
				Name:       "document room",
				Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/docs/persistence.go:lockDocumentRoom",
				Previous:   `select pg_advisory_xact_lock(hashtext($1))`,
				Args:       []any{"mixed-release-room"},
				Current: func(ctx context.Context, tx pgx.Tx) error {
					return lockDocumentRoom(ctx, tx, "mixed-release-room")
				},
				Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory,
			},
		})
	})
	for _, path := range []string{"default", "shadowed", "advisory"} {
		t.Run(path, func(t *testing.T) {
			database := roomBindingStore(t, path)
			room := createDocument(t, database, "before")
			for _, operation := range []string{"session", "try", "append", "shutdown"} {
				t.Run(operation, func(t *testing.T) {
					ctx, cancel := context.WithCancel(testwait.Context(t))
					defer cancel()
					recorder := &roundTripRecorder{}
					traced := storetest.TracedStore(t, database, recorder)
					begin := func() pgx.Tx {
						tx, err := traced.Pool.Begin(ctx)
						if err != nil {
							t.Fatal(err)
						}
						testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
						return tx
					}
					holder := begin()
					if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, room); err != nil {
						t.Fatal(err)
					}
					persistence := NewPgVersioned(traced)
					acquired := make(chan uint32, 1)
					released := make(chan struct{})
					release := sync.OnceFunc(func() { close(released) })
					var running []<-chan struct{}
					defer func() {
						cancel()
						release()
						_ = holder.Rollback(context.Background())
						for _, exited := range running {
							<-exited
						}
					}()
					start := func(run func() error) <-chan error {
						done := make(chan error, 1)
						exited := make(chan struct{})
						running = append(running, exited)
						go func() {
							defer close(exited)
							done <- run()
						}()
						return done
					}
					hold := func(q store.Queryer, pid uint32) error {
						var offset int64
						if path == "advisory" {
							offset = 1
						}
						var held bool
						if err := q.QueryRow(ctx, `select exists(select from pg_catalog.pg_locks
							where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory' and granted and objsubid = 1
								and classid = (((hashtext($1)::bigint + $2::bigint) >> 32) & 4294967295)::oid
								and objid = ((hashtext($1)::bigint + $2::bigint) & 4294967295)::oid)`, room, offset).Scan(&held); err != nil {
							return err
						}
						if !held {
							return errors.New("the room operation did not hold the previous release's advisory identity")
						}
						read, err := readRoomQueryMembers(ctx, q, room, true)
						if err != nil {
							return fmt.Errorf("inspect the held room lock: %w", err)
						}
						if path == "advisory" {
							var previous bool
							if err := q.QueryRow(ctx, `select exists (
								select 1 from pg_locks
								where locktype = 'advisory' and pid = pg_backend_pid() and granted and objsubid = 1
									and classid = ((hashtext($1)::bigint >> 32) & 4294967295)::oid
									and objid = (hashtext($1)::bigint & 4294967295)::oid)`, room).Scan(&previous); err != nil {
								return err
							}
							if read.locked != previous || previous {
								return errors.New("the room-lock reader differs from the previous inspector on a shifted advisory identity")
							}
						} else if !read.locked {
							return errors.New("the room-lock reader did not find the current operation's lock")
						}
						acquired <- pid
						select {
						case <-released:
							return nil
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					var run func() error
					switch operation {
					case "shutdown":
						writer := begin()
						service := &Service{}
						service.shutdownRooms.Store(room, struct{}{})
						if err := service.lockSettlementCursor(ctx, writer, room); err == nil {
							t.Fatal("shutdown acquired the previous release's held room lock")
						}
						run = func() error {
							defer writer.Rollback(context.Background())
							if err := service.lockSettlementCursor(ctx, writer, room); err != nil {
								return err
							}
							return hold(writer, writer.Conn().PgConn().PID())
						}
					case "session", "try":
						if operation == "try" {
							err := persistence.lockRoom(ctx, room, false, traced.Pool, func(*pgxpool.Conn) error {
								return errors.New("try entered while the previous release held the room")
							})
							if !errors.Is(err, errRoomLockBusy) {
								t.Fatalf("try under the previous release's holder = %v, want errRoomLockBusy", err)
							}
						}
						run = func() error {
							return persistence.lockRoom(ctx, room, operation == "session", traced.Pool, func(conn *pgxpool.Conn) error {
								return hold(conn, conn.Conn().PgConn().PID())
							})
						}
					case "append":
						update := newProofHistory(t, 409).write("after\n")
						var heldErr error
						persistence.beforeAppendUnlock = func(_ string, conn *pgxpool.Conn) {
							heldErr = hold(conn, conn.Conn().PgConn().PID())
						}
						run = func() error {
							if _, err := persistence.AppendUpdate(ctx, room, update); err != nil {
								return err
							}
							return heldErr
						}
					}
					recorder.reset()
					var done <-chan error
					if operation == "session" || operation == "append" {
						done = start(run)
						conn := recorder.connOf(t, room, "pg_advisory_lock(hashtext(", done)
						if err, early := storetest.WaitForQueuedBehind(t, holder, conn.PgConn().PID(), done); early {
							t.Fatalf("the room operation answered while the previous release held its lock: %v", err)
						}
					}
					if err := holder.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					if done == nil {
						done = start(run)
					}
					var pid uint32
					select {
					case pid = <-acquired:
					case err := <-done:
						t.Fatalf("the current room operation ended before its lock grant: %v", err)
					case <-ctx.Done():
						t.Fatalf("wait for the current room lock grant: %v", ctx.Err())
					}
					pooled, err := database.Pool.Acquire(ctx)
					if err != nil {
						t.Fatal(err)
					}
					oldWaiter := pooled.Hijack()
					testcleanup.Add(t, func() { _ = oldWaiter.Close(context.Background()) })
					oldDone := start(func() error {
						_, err := oldWaiter.Exec(ctx, `select pg_advisory_lock(hashtext($1))`, room)
						return err
					})
					if err, early := storetest.WaitForQueuedBehindBackend(t, database, pid, oldWaiter.PgConn().PID(), oldDone); early {
						t.Fatalf("the previous release acquired the current operation's room lock before release: %v", err)
					}
					release()
					if err := testwait.Receive(t, "the current room operation to finish", done); err != nil {
						t.Fatal(err)
					}
					if err := testwait.Receive(t, "the previous release's room waiter after release", oldDone); err != nil {
						t.Fatal(err)
					}
					var freed bool
					if err := oldWaiter.QueryRow(ctx, `select pg_advisory_unlock(hashtext($1))`, room).Scan(&freed); err != nil || !freed {
						t.Fatalf("the previous release's room unlock: freed %t, %v", freed, err)
					}
				})
			}
		})
	}
}

func TestRoomLockInspectionUsesTheSignedPreviousReleaseKey(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"default", "shadowed"} {
		t.Run(path, func(t *testing.T) {
			database := lockHashStore(t, storetest.Open(t), path == "shadowed")
			ctx := testwait.Context(t)
			var room string
			if err := database.Pool.QueryRow(ctx, `select 'signed-room-' || n from generate_series(1, 1000) n
				where hashtext('signed-room-' || n) < 0 limit 1`).Scan(&room); err != nil {
				t.Fatal(err)
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, room); err != nil {
				t.Fatal(err)
			}
			if read, err := readRoomQueryMembers(ctx, tx, room, true); err != nil || !read.locked {
				t.Fatalf("the negative previous-release key is held: %t, %v", read.locked, err)
			}
			if read, err := readRoomQueryMembers(ctx, tx, room, false); err != nil || read.locked {
				t.Fatalf("lock inspection disabled: locked %t, %v", read.locked, err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if read, err := readRoomQueryMembers(ctx, database.Pool, room, true); err != nil || read.locked {
				t.Fatalf("the negative previous-release key after release: held %t, %v", read.locked, err)
			}
		})
	}
}
