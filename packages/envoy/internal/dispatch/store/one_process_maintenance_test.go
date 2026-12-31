package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const oneProcessMaintenanceVersion = 20261230125920

const maintenanceWorkersQuery = `select setting, source from pg_settings where name = 'max_parallel_maintenance_workers'`

// The migration gives the database, not a role, max_parallel_maintenance_workers = 0, so each
// session of every login there starts with it, and a session may set another value. It applies as
// production's role applies it: a login with neither superuser nor createrole that is a member of
// the role owning the database, as a built-in login of Cloud SQL is of cloudsqlsuperuser, through
// the runner's Exec in a transaction of its own. That login owns no other database of the server,
// so a migration that set another database's or the server's defaults would fail to apply. A
// second login, which holds no membership, then reads 0 from the database's settings
// (pg_settings.source "database") in a new session. The down file, run by the migrating login as
// an operator runs it (runDownFileAs), takes the setting away and deletes the migration's version
// row. The roles span the cluster, so they take random names and are dropped with the test's
// database when the test ends (dropRoleAfterTestDatabase). A server whose login cannot create a
// role skips the test outside CI, saying so.
//
// Control: before the migration the second login's session reads the setting from another source,
// and the test fails at that point if it reads it from the database. With the DO block's body
// replaced by null, the catalog holds no such setting and the second login's new session reads the
// server's value, so both checks fail.
func TestEveryLoginStartsWithOneProcessForMaintenance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	database := s.Pool.Config().ConnConfig.Database
	suffix := randomDatabaseSuffix(t)
	owner, migrator, reader := "maintenance_owner_"+suffix, "maintenance_migrator_"+suffix, "maintenance_reader_"+suffix
	password := randomDatabaseSuffix(t)
	if _, err := s.Pool.Exec(ctx, "create role "+owner+" nologin"); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42501" {
			testdb.SkipOutsideCI(t, "the test server's login cannot create the roles the migration runs as (it needs CREATEROLE or superuser): %v", err)
		}
		t.Fatalf("create the role that owns the database: %v", err)
	}
	t.Cleanup(func() {
		testwait.Until(t, "the logins' sessions to end", func() (struct{}, bool) {
			var sessions int
			if err := s.Pool.QueryRow(context.Background(), "select count(*) from pg_stat_activity where usename = any($1)", []string{migrator, reader}).Scan(&sessions); err != nil {
				t.Fatalf("count the logins' sessions: %v", err)
			}
			return struct{}{}, sessions == 0
		})
		for _, role := range []string{migrator, reader, owner} {
			dropRoleAfterTestDatabase(t, s, role)
		}
	})
	for _, statement := range []string{
		"grant " + owner + " to current_user with set true, inherit true",
		"create role " + migrator + " login nosuperuser nocreaterole password '" + password + "' in role " + owner,
		"create role " + reader + " login nosuperuser nocreaterole password '" + password + "'",
		"alter database " + database + " owner to " + owner,
		"grant connect on database " + database + " to " + migrator + ", " + reader,
	} {
		if _, err := s.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	config, err := pgx.ParseConfig(s.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("parse the database's URL: %v", err)
	}
	connect := func(user, in, what string) *pgx.Conn {
		t.Helper()
		as := config.Copy()
		as.User, as.Password, as.Database = user, password, in
		conn, err := pgx.ConnectConfig(ctx, as)
		if err != nil {
			t.Fatalf("connect as %s to %s for %s: %v", user, in, what, err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	workers := func(conn *pgx.Conn, what string) (setting, source string) {
		t.Helper()
		if err := conn.QueryRow(ctx, maintenanceWorkersQuery).Scan(&setting, &source); err != nil {
			t.Fatalf("%s: read max_parallel_maintenance_workers: %v", what, err)
		}
		return setting, source
	}

	if setting, source := workers(connect(reader, database, "the control"), "control: a session of the second login before the migration"); source == "database" {
		t.Fatalf("control: before the migration a session of the second login reads max_parallel_maintenance_workers %s from the database's settings, want another source", setting)
	}
	var superuser, createrole, member bool
	runner := connect(migrator, database, "the migration")
	if err := runner.QueryRow(ctx, "select rolsuper, rolcreaterole, pg_has_role(current_user, $1, 'usage') from pg_roles where rolname = current_user", owner).Scan(&superuser, &createrole, &member); err != nil {
		t.Fatalf("read the migrating login's attributes: %v", err)
	}
	if superuser || createrole || !member {
		t.Fatalf("the migrating login is superuser %t, createrole %t and a member of the database's owner %t; want a member that is neither, as production's role", superuser, createrole, member)
	}

	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == oneProcessMaintenanceVersion })
	if at < 0 {
		t.Fatalf("no embedded migration carries version %d", oneProcessMaintenanceVersion)
	}
	tx, err := runner.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the migration's transaction: %v", err)
	}
	if err := pgmigrate.Exec(ctx, tx, migrations[at], nil); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("apply %s as a member of the database's owner: %v", migrations[at].Name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", migrations[at].Name, err)
	}

	var settings []string
	if err := s.Pool.QueryRow(ctx, `select coalesce((select setconfig from pg_db_role_setting
		where setrole = 0 and setdatabase = (select oid from pg_database where datname = current_database())), '{}')`).Scan(&settings); err != nil {
		t.Fatalf("read the database's settings: %v", err)
	}
	if !slices.Contains(settings, "max_parallel_maintenance_workers=0") {
		t.Errorf("pg_db_role_setting holds %q for every role in this database, want max_parallel_maintenance_workers=0 among them", settings)
	}
	after := connect(reader, database, "the reading after the migration")
	if setting, source := workers(after, "a new session of the second login"); setting != "0" || source != "database" {
		t.Errorf("a new session of the second login reads max_parallel_maintenance_workers %s from %q, want 0 from \"database\"", setting, source)
	}
	if _, err := after.Exec(ctx, "set max_parallel_maintenance_workers = 2"); err != nil {
		t.Fatalf("set the session's own max_parallel_maintenance_workers: %v", err)
	}
	if setting, source := workers(after, "the session after its own set"); setting != "2" || source != "session" {
		t.Errorf("after its own set the session reads max_parallel_maintenance_workers %s from %q, want 2 from \"session\"", setting, source)
	}
	runDownFileAs(t, s, runner, migrator, migrations[at])
	if setting, source := workers(connect(reader, database, "the reading after the down file"), "a new session of the second login after the down file"); source == "database" {
		t.Errorf("after %s a new session reads max_parallel_maintenance_workers %s from the database's settings, want the server's value again", migrations[at].DownName, setting)
	}
}
