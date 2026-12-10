package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// rowQueryer is what a connection of any kind answers a read through.
type rowQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// changeLogSettingOf is what the connection q reads as ChangeLogSetting, "" where the session has
// none. It reads over the simple protocol, so a connection whose prepared statements `discard all`
// dropped reads it as any other does.
func changeLogSettingOf(t *testing.T, q rowQueryer) string {
	t.Helper()
	var value string
	if err := q.QueryRow(context.Background(), `select coalesce(current_setting($1, true), '')`, pgx.QueryExecModeSimpleProtocol, ChangeLogSetting).Scan(&value); err != nil {
		t.Fatalf("read %s: %v", ChangeLogSetting, err)
	}
	return value
}

// TestEveryConnectionOfThisBuildSendsTheChangeLogSetting: Postgres accepts the dotted custom
// setting ChangeLogSetting in the startup message (sessionSettings), and every kind of connection
// this build opens reads it as 'pending': a connection of the shared pool, and the same connection
// after `discard all` (pgmigrate.ResetSession), which keeps a startup default; the connection a
// hold waits on and then runs its transaction on (Pool.BeginHolding); a listener and a dedicated
// connection of the separate pools (Pool.Listener, Pool.Dedicated); the document rooms' pool
// (Pool.Rooms); a connection of its own opened from ConnConfig (Census, CheckVersions); and a pool
// configured as the transaction observer's (configureObserver). The control is a connection of the
// same configuration with the setting removed, which reads none. On a connection of this build a
// delivery write's change row goes to the outbox, and on the control's into the log, so the setting
// is the one the change log's function reads (migration 20261210105529).
func TestEveryConnectionOfThisBuildSendsTheChangeLogSetting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	var version string
	if err := database.Pool.QueryRow(ctx, `select current_setting('server_version')`).Scan(&version); err != nil {
		t.Fatalf("read the server's version: %v", err)
	}
	t.Logf("server version %s", version)
	require := func(t *testing.T, what string, q rowQueryer) {
		t.Helper()
		if got := changeLogSettingOf(t, q); got != "pending" {
			t.Errorf("%s reads %s as %q, want pending", what, ChangeLogSetting, got)
		}
	}

	t.Run("a connection of the shared pool, and after discard all", func(t *testing.T) {
		conn, err := database.Pool.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		require(t, "a pooled connection", conn)
		if _, err := conn.Exec(ctx, `discard all`); err != nil {
			t.Fatalf("discard all: %v", err)
		}
		require(t, "a pooled connection after discard all", conn)
	})
	t.Run("a held connection", func(t *testing.T) {
		tx, err := database.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldKeys(RoomKey("change-log-setting-test")))
		if err != nil {
			t.Fatalf("begin holding: %v", err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		require(t, "a held connection's transaction", tx)
	})
	t.Run("a listener and a dedicated connection", func(t *testing.T) {
		listener, err := database.Pool.Listener(ctx)
		if err != nil {
			t.Fatalf("open a listener: %v", err)
		}
		defer func() { _ = listener.Close(context.Background()) }()
		require(t, "a listener connection", listener)
		dedicated, err := database.Pool.Dedicated(ctx, "change-log-setting-test")
		if err != nil {
			t.Fatalf("open a dedicated connection: %v", err)
		}
		defer func() { _ = dedicated.Close(context.Background()) }()
		require(t, "a dedicated connection", dedicated)
	})
	t.Run("the document rooms' pool", func(t *testing.T) {
		rooms, err := database.Pool.Rooms()
		if err != nil {
			t.Fatalf("open the rooms' pool: %v", err)
		}
		require(t, "a connection of the rooms' pool", rooms)
	})
	t.Run("a connection of its own from ConnConfig", func(t *testing.T) {
		config, err := ConnConfig(database.Pool.Config().ConnConfig.ConnString())
		if err != nil {
			t.Fatal(err)
		}
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			t.Fatalf("connect with ChangeLogSetting in the startup message: %v", err)
		}
		defer func() { _ = conn.Close(context.Background()) }()
		require(t, "a ConnConfig connection", conn)
	})
	t.Run("the transaction observer's pool", func(t *testing.T) {
		config := database.Pool.Config()
		configureObserver(config)
		observer, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		defer observer.Close()
		var timeout string
		if err := observer.QueryRow(ctx, `select current_setting('statement_timeout')`).Scan(&timeout); err != nil {
			t.Fatal(err)
		}
		if timeout != "1s" {
			t.Fatalf("the observer's pool reads statement_timeout %q, want 1s: it is not the observer's configuration", timeout)
		}
		require(t, "the observer's connection", observer)
	})

	config := database.Pool.Config()
	delete(config.ConnConfig.RuntimeParams, ChangeLogSetting)
	previous, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	if got := changeLogSettingOf(t, previous); got != "" {
		t.Fatalf("a connection without the setting reads %q, want none: the reads above prove nothing", got)
	}
	insert := `insert into delivery_session_groups (name, created_by, updated_by) values ($1, '{"kind":"system","id":"test"}', '{"kind":"system","id":"test"}')`
	routed := func(t *testing.T, q interface {
		Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
		rowQueryer
	}, name string) (pending, logged int) {
		t.Helper()
		var before int
		if err := q.QueryRow(ctx, `select count(*) from delivery_changes where kind = 'session_group'`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		if _, err := q.Exec(ctx, insert, name); err != nil {
			t.Fatalf("write the group %s: %v", name, err)
		}
		if err := q.QueryRow(ctx, `select (select count(*) from delivery_changes_pending where kind = 'session_group'),
			(select count(*) from delivery_changes where kind = 'session_group') - $1`, before).Scan(&pending, &logged); err != nil {
			t.Fatal(err)
		}
		return pending, logged
	}
	if pending, logged := routed(t, database.Pool, "This build's group"); pending != 1 || logged != 0 {
		t.Errorf("this build's group write left %d rows in the outbox and %d in the log, want 1 and 0", pending, logged)
	}
	if pending, logged := routed(t, previous, "A previous build's group"); pending != 1 || logged != 1 {
		t.Errorf("a previous build's group write left the outbox at %d rows and %d in the log, want the 1 from before and 1", pending, logged)
	}
}
