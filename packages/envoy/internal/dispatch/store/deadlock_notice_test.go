package store_test

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestEveryWritingPoolReceivesTheActingNotice(t *testing.T) {
	t.Parallel()
	database := store.OpenMigratedForTest(t)
	storetest.CopiesActing(t, database)
	ctx := store.WithViewer(t.Context(), model.Viewer{Open: true})
	var forwarded atomic.Int64
	system := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		previous := config.ConnConfig.OnNotice
		config.ConnConfig.OnNotice = func(connection *pgconn.PgConn, notice *pgconn.Notice) {
			if notice.Message == "dispatch: rule project acting" {
				forwarded.Add(1)
			}
			if previous != nil {
				previous(connection, notice)
			}
		}
	})
	request, err := store.OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, request.Close)
	pools := map[string]*store.Pool{"system": system.Pool, "request": request}
	for name, open := range map[string]func() (*pgxpool.Pool, error){
		"room appends": system.Pool.RoomAppends,
		"compaction":   system.Pool.Compaction,
		"horizon":      system.Pool.Horizon,
	} {
		pool, err := open()
		if err != nil {
			t.Fatal(err)
		}
		pools[name] = store.NewPool(pool)
	}
	for name, open := range map[string]func() (*store.Pool, error){"outbox": system.Pool.Outbox, "text trees": system.Pool.TextTrees} {
		pool, err := open()
		if err != nil {
			t.Fatal(err)
		}
		pools[name] = pool
	}
	leases, err := system.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leasePool, err := leases.ForAll("notice receipt")
	if err != nil {
		t.Fatal(err)
	}
	pools["leases"] = store.NewPool(leasePool)
	for name, pool := range pools {
		t.Run(name, func(t *testing.T) {
			tries := 0
			before := forwarded.Load()
			err := store.RetryDeadlock(ctx, pool, name, func(tx pgx.Tx) error {
				tries++
				var level string
				if err := tx.QueryRow(ctx, `show client_min_messages`).Scan(&level); err != nil {
					return err
				}
				if level != "notice" {
					return fmt.Errorf("client_min_messages = %q, want notice", level)
				}
				if _, err := tx.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id)
					values ('artifact', '00000000-0000-4000-8000-000000000001', 'issue', 'ACME-404') on conflict do nothing`); err != nil {
					return err
				}
				if tries == 1 {
					_, err := tx.Exec(ctx, `do $$ begin raise exception 'the first attempt is rolled back' using errcode = '40P01'; end $$`)
					return err
				}
				return nil
			})
			if err != nil || tries != 2 {
				t.Fatalf("tries=%d error=%v, want two attempts and a commit", tries, err)
			}
			if forwarded.Load() <= before {
				t.Fatal("the existing notice callback received no acting notice")
			}
			if _, err := system.Pool.Exec(ctx, `delete from refs where from_id = '00000000-0000-4000-8000-000000000001'`); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestADeadlockNoticeBelongsToOnlyItsAttempt(t *testing.T) {
	t.Parallel()
	database := store.OpenMigratedForTest(t)
	storetest.CopiesActing(t, database)
	ctx := t.Context()
	tries := 0
	err := store.RetryDeadlock(ctx, database.Pool, "attempt isolation", func(tx pgx.Tx) error {
		tries++
		if tries == 1 {
			if _, err := tx.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id)
				values ('artifact', '00000000-0000-4000-8000-000000000002', 'issue', 'ACME-404')`); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `do $$ begin raise exception 'the attempt is rolled back' using errcode = '40P01'; end $$`)
		return err
	})
	var refused *pgconn.PgError
	if tries != 2 || !errors.As(err, &refused) || refused.Code != "40P01" {
		t.Fatalf("tries=%d error=%v, want the second attempt's unmarked deadlock", tries, err)
	}
}
