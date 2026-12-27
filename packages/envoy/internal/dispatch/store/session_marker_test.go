package store

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const markedSession = `holder "on", locks ["20261224/3158/2 ShareLock"]`

func readSession(ctx context.Context, t *testing.T, conn *pgx.Conn) (marks, timeout string) {
	t.Helper()
	var locks []string
	var holder string
	if err := conn.QueryRow(ctx, `
		select coalesce(current_setting('dispatch.request_key_holder', true), ''),
		       coalesce(current_setting('`+defaultStatementTimeout+`', true), ''),
		       array(select format('%s/%s/%s %s', classid, objid, objsubid, mode) from pg_locks
		             where pid = pg_backend_pid() and locktype = 'advisory' and granted order by 1)`).
		Scan(&holder, &timeout, &locks); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("holder %q, locks %q", holder, locks), timeout
}

// Each pool of a process, its listener's included, opens sessions that show the build. A pool added
// to Pool fails here until it has an opener.
func TestEveryPoolsSessionsShowTheirBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Pool.Close()
	pool := database.Pool
	listener, err := pool.Listener(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close(context.Background())
	if marks, _ := readSession(ctx, t, listener); marks != markedSession {
		t.Errorf("the listener's session: %s, want %s", marks, markedSession)
	}
	for _, open := range []func() error{
		func() error { _, err := pool.Rooms(); return err },
		func() error { _, err := pool.RoomAppends(); return err },
		func() error { _, err := pool.Leases(); return err },
		func() error { _, err := pool.Outbox(); return err },
		func() error { _, err := pool.Compaction(); return err },
		func() error { _, err := pool.TextTrees(); return err },
		func() error { _, err := pool.Horizon(); return err },
		func() error { _, err := pool.githubGraphQLPool(true); return err },
		func() error { _, err := pool.githubGraphQLPool(false); return err },
		func() error { _, err := pool.sessionLockPool(); return err },
		func() error { _, err := pool.healthPool(); return err },
		pool.OpenRelay,
	} {
		if err := open(); err != nil {
			t.Fatal(err)
		}
	}
	fields := reflect.ValueOf(pool).Elem()
	for i := range fields.NumField() {
		name := fields.Type().Field(i).Name
		var opened *pgxpool.Pool
		switch fields.Type().Field(i).Type {
		case reflect.TypeFor[*pgxpool.Pool]():
			opened = (*pgxpool.Pool)(fields.Field(i).UnsafePointer())
		case reflect.TypeFor[atomic.Pointer[pgxpool.Pool]]():
			opened = pool.relay.Load()
		default:
			continue
		}
		if opened == nil {
			t.Errorf("nothing here opens the pool %s, so its sessions are unread", name)
			continue
		}
		if err := opened.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
			if marks, _ := readSession(ctx, t, conn.Conn()); marks != markedSession {
				t.Errorf("a session of the pool %s: %s, want %s", name, marks, markedSession)
			}
			return nil
		}); err != nil {
			t.Errorf("take a session of the pool %s: %v", name, err)
		}
	}
}

// The end of a session key resets the pooled session that held it, which frees each of its locks and
// clears its settings back to those it started with. The session goes back to the pool with the
// marker's lock, its setting and its recorded default statement_timeout, and with no other lock.
func TestASessionKeysEndLeavesTheSessionItsMarker(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, err := Open(ctx, testDatabaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Pool.Close()
	var kept *pgx.Conn
	var recorded string
	take := advisorystore.LockClickHouseMigration()
	if err := database.withSessionKey(ctx, take, clickHouseMigrationLockKey, clickHouseKeyName, func(_ context.Context, conn *pgxpool.Conn) error {
		kept = conn.Conn()
		var held string
		if held, recorded = readSession(ctx, t, kept); strings.Count(held, " ExclusiveLock") != 1 {
			t.Errorf("under the session key: %s, want the key's lock beside the marker's", held)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if kept.IsClosed() {
		t.Fatal("the session key's end closed its session, so this shows nothing of a reset one")
	}
	marks, timeout := readSession(ctx, t, kept)
	if marks != markedSession {
		t.Errorf("the session after its session key ended: %s, want %s", marks, markedSession)
	}
	if recorded == "" || timeout != recorded {
		t.Errorf("the session's recorded default statement_timeout is %q after its session key ended, want the %q it opened with", timeout, recorded)
	}
}
