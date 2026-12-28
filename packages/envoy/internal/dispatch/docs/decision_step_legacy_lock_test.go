package docs

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDecisionStepLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"ordinary", "public advisory"} {
		t.Run(path, func(t *testing.T) {
			database := storetest.Open(t)
			if path == "public advisory" {
				if _, err := database.Pool.Exec(t.Context(), `
					create function public.pg_advisory_lock(pg_catalog.int8) returns void
					language sql as $$ select pg_catalog.pg_advisory_lock($1 + 1) $$;
					create function public.pg_try_advisory_lock(pg_catalog.int8) returns boolean
					language sql as $$ select pg_catalog.pg_try_advisory_lock($1 + 1) $$;
					create function public.pg_advisory_unlock(pg_catalog.int8) returns boolean
					language sql as $$ select pg_catalog.pg_advisory_unlock($1 + 1) $$`); err != nil {
					t.Fatal(err)
				}
				database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
					config.ConnConfig.RuntimeParams["search_path"] = "public,pg_catalog"
				})
			}
			for _, key := range []int64{decisionStepLock, decisionRestoreLock} {
				for _, currentHolder := range []bool{false, true} {
					t.Run(fmt.Sprintf("key=%d/current-holder=%t", key, currentHolder), func(t *testing.T) {
						t.Log("854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/docs/decision_step.go:stepConn.lock, release")
						ctx, cancel := context.WithCancel(testwait.Context(t))
						defer cancel()
						holderConn, err := database.Pool.Acquire(ctx)
						if err != nil {
							t.Fatal(err)
						}
						holder := &stepConn{conn: holderConn}
						defer holder.release(nil)
						waiterConn, err := database.Pool.Acquire(ctx)
						if err != nil {
							t.Fatal(err)
						}
						waiter := &stepConn{conn: waiterConn}
						defer func() {
							if waiter.conn != nil {
								waiter.release(nil)
							}
						}()
						if currentHolder {
							_, err = holder.lock(ctx, key, true)
						} else {
							holder.held = key
							_, err = holderConn.Exec(ctx, `select pg_advisory_lock($1)`, key)
						}
						if err != nil {
							t.Fatal(err)
						}
						want := key
						if path == "public advisory" {
							want++
						}
						var held int64
						if err := holderConn.QueryRow(ctx, `select (classid::pg_catalog.int8 << 32) | objid::pg_catalog.int8
							from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory'
								and granted and objsubid = 1`).Scan(&held); err != nil || held != want {
							t.Fatalf("the holder has key %d, want %d: %v", held, want, err)
						}
						try := func() (bool, error) {
							if !currentHolder {
								return waiter.lock(ctx, key, false)
							}
							var locked bool
							waiter.held = key
							err := waiterConn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, key).Scan(&locked)
							if err == nil && !locked {
								waiter.held = 0
							}
							return locked, err
						}
						if locked, err := try(); err != nil || locked {
							t.Fatalf("the try call acquired beside the earlier holder: %t, %v", locked, err)
						}
						done := make(chan error, 1)
						exited := make(chan struct{})
						go func() {
							defer close(exited)
							if !currentHolder {
								_, err := waiter.lock(ctx, key, true)
								done <- err
								return
							}
							waiter.held = key
							_, err := waiterConn.Exec(ctx, `select pg_advisory_lock($1)`, key)
							done <- err
						}()
						defer func() {
							cancel()
							_, _ = holderConn.Exec(context.Background(), `select pg_advisory_unlock($1)`, key)
							<-exited
						}()
						if err, early := storetest.WaitForQueuedBehindBackend(t, database, holderConn.Conn().PgConn().PID(), waiterConn.Conn().PgConn().PID(), done); early {
							t.Fatalf("the session waiter answered before release: %v", err)
						}
						if _, err := holderConn.Exec(ctx, `select pg_advisory_unlock($1)`, key); err != nil {
							t.Fatal(err)
						}
						holder.held = 0
						if err := testwait.Receive(t, "the decision step waiter after release", done); err != nil {
							t.Fatal(err)
						}
						if err := waiterConn.QueryRow(ctx, `select (classid::pg_catalog.int8 << 32) | objid::pg_catalog.int8
							from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory'
								and granted and objsubid = 1`).Scan(&held); err != nil || held != want {
							t.Fatalf("the waiter has key %d after release, want %d: %v", held, want, err)
						}
						var released bool
						if err := holderConn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, key).Scan(&released); err != nil || released {
							t.Fatalf("the earlier try call acquired while the waiter held the key: %t, %v", released, err)
						}
						unlock := waiter.held
						if key == decisionStepLock {
							if locked, err := waiter.takeRestoreLock(ctx, true); err != nil || !locked {
								t.Fatalf("the current restore transition acquired %t: %v", locked, err)
							}
							if err := holderConn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, key).Scan(&released); err != nil || !released {
								t.Fatalf("the restore transition freed the earlier step key: %t, %v", released, err)
							}
							if _, err := holderConn.Exec(ctx, `select pg_advisory_unlock($1)`, key); err != nil {
								t.Fatal(err)
							}
							unlock = decisionRestoreLock
						}
						waiter.release(nil)
						waiter.conn = nil
						if err := holderConn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, unlock).Scan(&released); err != nil || !released {
							t.Fatalf("the current release freed its key: %t, %v", released, err)
						}
						if _, err := holderConn.Exec(ctx, `select pg_advisory_unlock($1)`, unlock); err != nil {
							t.Fatal(err)
						}
					})
				}
			}
		})
	}
}
