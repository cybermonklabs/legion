package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// roleStatementTimeoutVersion is the migration that gives the role it runs as a default
// statement_timeout of RoleStatementTimeout in the database it runs in.
const roleStatementTimeoutVersion = 20261222100000

// roleSettingsQuery reads what pg_db_role_setting holds for the session's own role in the
// session's own database: the settings `alter role … in database … set` gives, and no setting of
// the role in every database or of the database for every role.
const roleSettingsQuery = `select coalesce((
	select setconfig from pg_db_role_setting
	where setrole = (select oid from pg_roles where rolname = current_user)
	  and setdatabase = (select oid from pg_database where datname = current_database())), '{}')`

// shownStatementTimeout is a statement_timeout of d as Postgres shows it: its whole milliseconds in
// the largest of the units d, h, min and s that holds them whole, else in ms, and 0 for none
// ("30s", "1min", "200ms").
func shownStatementTimeout(d time.Duration) string {
	ms := d.Milliseconds()
	if ms == 0 {
		return "0"
	}
	for _, unit := range []struct {
		name string
		ms   int64
	}{{"d", 24 * 60 * 60 * 1000}, {"h", 60 * 60 * 1000}, {"min", 60 * 1000}, {"s", 1000}} {
		if ms%unit.ms == 0 {
			return strconv.FormatInt(ms/unit.ms, 10) + unit.name
		}
	}
	return strconv.FormatInt(ms, 10) + "ms"
}

// requireStatementTimeout fails t unless the session query runs on shows statement_timeout want.
func requireStatementTimeout(t *testing.T, name, want string, query sessionQuery) {
	t.Helper()
	var got string
	if err := query(context.Background(), "show statement_timeout").Scan(&got); err != nil {
		t.Fatalf("%s: show statement_timeout: %v", name, err)
	}
	if got != want {
		t.Errorf("%s runs with statement_timeout %q, want %s", name, got, want)
	}
}

// The migration gives the server's role, in the server's database, a default statement_timeout of
// RoleStatementTimeout, so every session of that role there starts with it, whoever opens it: the
// catalog holds the setting for this role in this database (pg_db_role_setting), a plain
// connection that sends none of Dispatch's settings answers it, and so does each kind of session a
// second store opens (eachSessionDispatchOpens, the list TestEverySessionDispatchOpensRunsWithJITOff
// reads), opened after Migrate because a setting reaches only the sessions that start after it.
// The one session that sends a bound of its own, the display tree fill's pool, runs under that
// bound (TextTreeStatementTimeout) instead. The migration's text writes the value, which cannot
// read the constant, and this test holds the two equal. A transaction that sets a bound of its own
// runs under that bound (StatementTimeoutSetting).
// The database is one the test migrates itself, not a clone, since storetest gives each clone the setting itself.
//
// Control: move the migration's up and down files out of migrations/ and this fails: the catalog
// holds no setting for the role in the database, and a new session answers 0.
func TestTheServersRoleStartsEverySessionAtAThirtySecondStatementTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	migrating := openEmptyTestStore(t)
	if err := migrating.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	url := migrating.Pool.Config().ConnString()
	want := shownStatementTimeout(RoleStatementTimeout)

	var settings []string
	if err := migrating.Pool.QueryRow(ctx, roleSettingsQuery).Scan(&settings); err != nil {
		t.Fatalf("read the role's settings in its database: %v", err)
	}
	if !slices.Contains(settings, "statement_timeout="+want) {
		t.Errorf("pg_db_role_setting holds %q for this role in this database, want statement_timeout=%s among them", settings, want)
	}

	plain, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect without Dispatch's settings: %v", err)
	}
	t.Cleanup(func() { _ = plain.Close(context.Background()) })
	requireStatementTimeout(t, "a plain connection to the database", want, plain.QueryRow)

	second, err := Open(ctx, url)
	if err != nil {
		t.Fatalf("open a second store after the migration: %v", err)
	}
	t.Cleanup(second.Pool.Close)
	// ownBound holds the sessions that send a statement_timeout of their own over the role's
	// default: the display tree fill's pool, at TextTreeStatementTimeout
	// (TestEveryConnectionOfTheDisplayTreeFillsPoolBoundsItsStatements).
	ownBound := map[string]time.Duration{"the display tree fill pool": TextTreeStatementTimeout}
	eachSessionDispatchOpens(t, ctx, second, func(name string, query sessionQuery) {
		t.Helper()
		if bound, ok := ownBound[name]; ok {
			requireStatementTimeout(t, "the second store's "+name, shownStatementTimeout(bound), query)
			return
		}
		requireStatementTimeout(t, "the second store's "+name, want, query)
	})

	tx, err := second.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	if _, err := tx.Exec(ctx, StatementTimeoutSetting(15*time.Second)); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("%s: %v", StatementTimeoutSetting(15*time.Second), err)
	}
	requireStatementTimeout(t, "a transaction under StatementTimeoutSetting(15s)", shownStatementTimeout(15*time.Second), tx.QueryRow)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the transaction back: %v", err)
	}
}

// A migration uses the runner's bound (pgmigrate.MigrationStatementTimeout), unless it declares
// its own (-- pgmigrate:statement-timeout). Each row applies a fixture to a fresh database whose
// role default is 200 ms. An undeclared half-second statement applies under the runner's bound.
// An explicit 200 ms declaration ends it with SQLSTATE 57014 and the migration's name; a
// declaration of 2 s lets it apply. A concurrent build that waits half a second behind another
// transaction applies, since a build runs with no statement bound (pgmigrate's indexBuildSettings).
// After each row every connection of the store's pool of four answers 200ms: the runner leaves
// no bound of its own on a pooled connection. The real half-second waits make this test serial.
//
//nolint:paralleltest // each row runs the migration runner's statements under a 200 ms role default (testdb.WithRoleStatementTimeout) beside half-second waits (pg_sleep, a held lock), and its bound must end only the statements it names: parallel tests' load could push another statement past that 200 ms.
func TestAMigrationUsesItsOwnBoundAndRestoresTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	const (
		roleDefault = 200 * time.Millisecond
		poolSize    = 4
	)
	held := 500 * time.Millisecond
	things := &fstest.MapFile{Data: []byte("create table things (id integer)")}
	for _, row := range []struct {
		name string
		set  fstest.MapFS
		// behindAHolder applies the set's first migration, then the rest while a transaction of
		// another connection writes things, which it ends once a statement of the migration has
		// waited behind it for held.
		behindAHolder bool
		// refused is the migration its declared bound ends, "" where every migration applies.
		refused string
	}{
		{
			name: "a migration that declares no bound uses the runner's bound",
			set:  fstest.MapFS{"migrations/0001_sleep.up.sql": {Data: []byte("select pg_sleep(0.5)")}},
		},
		{
			name:    "a migration's shorter declared bound ends its statement",
			set:     fstest.MapFS{"migrations/0001_sleep.up.sql": {Data: []byte("-- pgmigrate:statement-timeout 200ms\nselect pg_sleep(0.5)")}},
			refused: "0001_sleep.up.sql",
		},
		{
			name: "a migration that declares a longer bound runs under it",
			set:  fstest.MapFS{"migrations/0001_sleep.up.sql": {Data: []byte("-- pgmigrate:statement-timeout 2s\nselect pg_sleep(0.5)")}},
		},
		{
			name: "a concurrent build runs past the role's default",
			set: fstest.MapFS{
				"migrations/0001_things.up.sql":    things,
				"migrations/0002_things_id.up.sql": {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists things_id on things (id)")},
			},
			behindAHolder: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			admin := adminDatabaseURL(t)
			url := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
			config, err := PoolConfig(url)
			if err != nil {
				t.Fatalf("parse the database's URL: %v", err)
			}
			adminExec(t, admin, testdb.WithRoleStatementTimeout(config.ConnConfig.Database, roleDefault))
			config.MaxConns = poolSize
			pool, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatalf("open the pool: %v", err)
			}
			t.Cleanup(pool.Close)
			s := &Store{Pool: NewPool(pool)}
			requireStatementTimeout(t, "a pooled connection before the migrations", shownStatementTimeout(roleDefault), s.Pool.QueryRow)

			if row.behindAHolder {
				err = migrateBehindAHolder(t, s, row.set, held)
			} else {
				err = s.migrate(ctx, row.set)
			}
			var pgErr *pgconn.PgError
			switch {
			case row.refused == "" && err != nil:
				t.Errorf("migrate = %v, want every migration applied", err)
			case row.refused != "" && (!errors.As(err, &pgErr) || pgErr.Code != "57014" || !strings.Contains(err.Error(), row.refused)):
				t.Errorf("migrate = %v, want %s ended by its declared statement_timeout (SQLSTATE 57014), naming it", err, row.refused)
			}

			var conns []*pgxpool.Conn
			for i := range poolSize {
				conn, err := s.Pool.Acquire(ctx)
				if err != nil {
					t.Fatalf("acquire pooled connection %d: %v", i, err)
				}
				conns = append(conns, conn)
			}
			for i, conn := range conns {
				requireStatementTimeout(t, "pooled connection "+strconv.Itoa(i+1)+" after the migrations", shownStatementTimeout(roleDefault), conn.QueryRow)
			}
			for _, conn := range conns {
				conn.Release()
			}
		})
	}
}

// migrateBehindAHolder applies set's first migration to s, then the whole set while a transaction
// of a connection of its own holds a write on things, the table the first migration creates. Once
// a backend of the database has waited behind that transaction for held, it commits the
// transaction, and it answers what the whole set's migrate answered. A migrate that ends before
// any backend waits behind the holder fails t with its answer. The wait is read on a third
// connection, outside the holder's transaction, since a transaction reads pg_stat_activity once.
func migrateBehindAHolder(t *testing.T, s *Store, set fstest.MapFS, held time.Duration) error {
	t.Helper()
	ctx := context.Background()
	if err := s.migrate(ctx, fstest.MapFS{"migrations/0001_things.up.sql": set["migrations/0001_things.up.sql"]}); err != nil {
		t.Fatalf("migrate to 0001: %v", err)
	}
	holder, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder's transaction: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	var pid int32
	if err := holder.QueryRow(ctx, "insert into things values (1) returning pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("hold a write on things: %v", err)
	}
	watcher := connectForTest(t, ctx, s)
	done := make(chan error, 1)
	go func() { done <- s.migrate(ctx, set) }()
	testwait.Until(t, "a migration to wait behind the transaction that writes things", func() (struct{}, bool) {
		select {
		case err := <-done:
			t.Fatalf("migrate returned %v before any statement of it waited behind the transaction that writes things", err)
		default:
		}
		var waiting bool
		if err := watcher.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and $1::integer = any(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatalf("read whether a migration waits behind the holder: %v", err)
		}
		return struct{}{}, waiting
	})
	testwait.Span(t, held, "no state shows whether the role's default statement_timeout will cut the migration's wait behind the holder, since it stays queued either way; synctest.Wait does not reach a Postgres backend; and the one later action, the holder's commit, ends the wait, so the holder answers late on purpose, past that default")
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the holder's write: %v", err)
	}
	return testwait.Receive(t, "the migrate behind the holder to return", done)
}

// The migration applies as production's role applies it: as the role itself, a login with neither
// superuser nor createrole, given connect and create on its database and nothing else, through the
// runner's Exec in a transaction of its own. A role may give itself a default in a database, so the
// migration needs no privilege the server's role lacks: pg_db_role_setting then holds the setting
// for that role in that database, and a new session of the role answers it. Before the migration
// the role's session answers 0, the server's default, so the setting is the migration's. The role
// spans the cluster, so it takes a random name and is dropped with the test's database when the
// test ends (dropRoleAfterTestDatabase), once none of its sessions is left. A server whose login
// cannot create a role skips the test outside CI, saying so.
func TestTheRoleDefaultMigrationAppliesAsTheRoleItself(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	database := s.Pool.Config().ConnConfig.Database
	role := "role_default_" + randomDatabaseSuffix(t)
	password := randomDatabaseSuffix(t)
	if _, err := s.Pool.Exec(ctx, "create role "+role+" login nosuperuser nocreaterole password '"+password+"'"); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42501" {
			testdb.SkipOutsideCI(t, "the test server's login cannot create the role the migration runs as (it needs CREATEROLE or superuser): %v", err)
		}
		t.Fatalf("create the role the migration runs as: %v", err)
	}
	t.Cleanup(func() {
		// A forced drop of the database ends a backend of the role only for a login that may
		// signal it, which a login with createrole alone may not, so the role's sessions, closed by
		// the cleanups registered after this one, are waited out first.
		testwait.Until(t, "the role's sessions to end", func() (struct{}, bool) {
			var sessions int
			if err := s.Pool.QueryRow(context.Background(), "select count(*) from pg_stat_activity where usename = $1", role).Scan(&sessions); err != nil {
				t.Fatalf("count the role's sessions: %v", err)
			}
			return struct{}{}, sessions == 0
		})
		dropRoleAfterTestDatabase(t, s, role)
	})
	if _, err := s.Pool.Exec(ctx, "grant connect, create on database "+database+" to "+role); err != nil {
		t.Fatalf("grant the role connect and create on its database: %v", err)
	}
	config, err := pgx.ParseConfig(s.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("parse the database's URL: %v", err)
	}
	config.User, config.Password = role, password
	asTheRole := func(what string) *pgx.Conn {
		t.Helper()
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			t.Fatalf("connect as the role for %s: %v", what, err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}

	before := asTheRole("the control")
	requireStatementTimeout(t, "control: a session of the role before the migration", "0", before.QueryRow)
	var superuser, createrole bool
	if err := before.QueryRow(ctx, "select rolsuper, rolcreaterole from pg_roles where rolname = current_user").Scan(&superuser, &createrole); err != nil {
		t.Fatalf("read the role's attributes: %v", err)
	}
	if superuser || createrole {
		t.Fatalf("the role is superuser %t and createrole %t, want neither, as production's role", superuser, createrole)
	}

	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == roleStatementTimeoutVersion })
	if at < 0 {
		t.Fatalf("no embedded migration carries version %d", roleStatementTimeoutVersion)
	}
	runner := asTheRole("the migration")
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the migration's transaction: %v", err)
	}
	if err := pgmigrate.Exec(ctx, tx, migrations[at], nil); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("apply %s as the role: %v", migrations[at].Name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", migrations[at].Name, err)
	}

	want := shownStatementTimeout(RoleStatementTimeout)
	after := asTheRole("the reading after the migration")
	var settings []string
	if err := after.QueryRow(ctx, roleSettingsQuery).Scan(&settings); err != nil {
		t.Fatalf("read the role's settings in its database: %v", err)
	}
	if !slices.Contains(settings, "statement_timeout="+want) {
		t.Errorf("pg_db_role_setting holds %q for the role in its database, want statement_timeout=%s among them", settings, want)
	}
	requireStatementTimeout(t, "a new session of the role after the migration", want, after.QueryRow)
}
