//go:build testhooks

package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func readRoleOfItsOwn(t *testing.T, st *Store, prefix string) string {
	t.Helper()
	role := prefix + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	t.Cleanup(func() { dropRoleAfterTestDatabase(t, st, role) })
	st.readRoleName = role
	return role
}

func restoredSet(role string) (set fstest.MapFS, grant string) {
	grant = "grant select (a) on read_role_probe to " + role + ";"
	return fstest.MapFS{
		"migrations/20261224052013_make_the_read_role.up.sql":  &fstest.MapFile{Data: []byte("create table read_role_probe (a int);")},
		"migrations/20261228155558_grant_the_read_role.up.sql": &fstest.MapFile{Data: []byte(grant)},
	}, grant
}

func requireTheProbeGrant(t *testing.T, st *Store, role string) {
	t.Helper()
	var granted, login bool
	if err := st.Pool.QueryRow(t.Context(), `select pg_catalog.has_column_privilege($1, 'read_role_probe', 'a', 'SELECT'), r.rolcanlogin
		from pg_catalog.pg_roles r where r.rolname = $1`, role).Scan(&granted, &login); err != nil {
		t.Fatalf("read the read role %s: %v", role, err)
	}
	if !granted || login {
		t.Fatalf("the read role %s: select on read_role_probe.a %v, can log in %v; want the grant and no login", role, granted, login)
	}
}

// A database restored into a cluster without dispatch_reader records 20261224052013, which makes the
// role, so a later migration's grant to the role stopped the run with 42704.
func TestTheRunnerMakesAnAbsentReadRoleBeforeAMigrationGrantsToIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openEmptyTestStore(t)
	role := readRoleOfItsOwn(t, st, "dispatch_reader_restored_")
	set, grant := restoredSet(role)
	if err := st.migrateThrough(ctx, set, readRoleMigration); err != nil {
		t.Fatalf("migrate through %d: %v", readRoleMigration, err)
	}
	if err := st.migrateThrough(ctx, set, readRoleMigration); err != nil {
		t.Fatalf("migrate through %d again, with nothing pending: %v", readRoleMigration, err)
	}
	if _, err := st.Pool.Exec(ctx, grant); !ReadSQLState(err).Is(pgerrcode.UndefinedObject) {
		t.Fatalf("control: the grant with the role absent, after a run with nothing pending: %v, want role does not exist (42704)", err)
	}
	if err := st.migrate(ctx, set); err != nil {
		t.Fatalf("migrate a grant to the absent read role after %d: %v", readRoleMigration, err)
	}
	requireTheProbeGrant(t, st, role)
}

func TestTheRunnerLeavesTheReadRoleAbsentBeforeTheMigrationThatMakesIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openEmptyTestStore(t)
	role := readRoleOfItsOwn(t, st, "dispatch_reader_unmade_")
	set := fstest.MapFS{
		"migrations/20261224025203_before_the_read_role.up.sql": &fstest.MapFile{Data: []byte("create table read_role_probe (a int);")},
		"migrations/20261224025204_after_it_runs.up.sql":        &fstest.MapFile{Data: []byte("alter table read_role_probe add column b int;")},
	}
	if err := st.migrateThrough(ctx, set, 20261224025203); err != nil {
		t.Fatal(err)
	}
	if err := st.migrate(ctx, set); err != nil {
		t.Fatal(err)
	}
	var absent, applied bool
	if err := st.Pool.QueryRow(ctx, `select pg_catalog.to_regrole($1) is null,
		exists (select from pg_catalog.pg_attribute where attrelid = 'read_role_probe'::regclass and attname = 'b' and not attisdropped)`,
		role).Scan(&absent, &applied); err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("the run left 20261224025204 unapplied: read_role_probe has no column b")
	}
	if !absent {
		t.Fatalf("the runner made the read role %s on a database that has not run %d", role, readRoleMigration)
	}
}

func asLogin(t *testing.T, s *Store, login, password string) *Store {
	t.Helper()
	st, err := Open(t.Context(), s.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open a second store on the test's database: %v", err)
	}
	config := st.Pool.Config()
	config.ConnConfig.User, config.ConnConfig.Password = login, password
	config.ConnConfig.RuntimeParams[idleTransactionSetting] = "0"
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open a pool as %s: %v", login, err)
	}
	st.Pool.pool.Close()
	st.Pool.pool = pool
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the login's pool to come back, so the pool closes", st.Pool.Close)
	})
	return withTestDeadline(t, st)
}

// A login that may not make roles, as the AWS one, stops at the runner's step with the refusal
// that Dispatch's start explains (the read role must exist first), before it applies a migration,
// so no migration records itself without its grant to the role.
func TestTheRunnerStopsBeforeAnyMigrationWhereItsLoginCannotMakeTheReadRole(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	admin := openEmptyTestStore(t)
	suffix := randomDatabaseSuffix(t)
	login, password, role := "dispatch_nocreaterole_"+suffix, randomDatabaseSuffix(t), "dispatch_reader_absent_"+suffix
	if _, err := admin.Pool.Exec(ctx, "create role "+login+" login nosuperuser nocreaterole password '"+password+"'"); err != nil {
		if ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			testdb.SkipOutsideCI(t, "the test server's login cannot create the login the runner runs as (it needs CREATEROLE or superuser): %v", err)
		}
		t.Fatalf("create the login that cannot make roles: %v", err)
	}
	t.Cleanup(func() {
		dropRoleAfterTestDatabase(t, admin, role)
		dropRoleAfterTestDatabase(t, admin, login)
	})
	database := pgx.Identifier{admin.Pool.Config().ConnConfig.Database}.Sanitize()
	for _, statement := range []string{"grant connect on database " + database + " to " + login, "grant usage, create on schema public to " + login} {
		if _, err := admin.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	st := asLogin(t, admin, login, password)
	st.readRoleName = role
	set, _ := restoredSet(role)
	set["migrations/20261228154400_before_the_grant.up.sql"] = &fstest.MapFile{Data: []byte("alter table read_role_probe add column b int;")}
	if err := st.migrateThrough(ctx, set, readRoleMigration); err != nil {
		t.Fatalf("migrate through %d as %s: %v", readRoleMigration, login, err)
	}
	err := st.migrate(ctx, set)
	if state := ReadSQLState(err); !state.Is(pgerrcode.InsufficientPrivilege) || state.PgError().Message != "permission denied to create role" {
		t.Fatalf("migrate as a login that cannot make roles: %v, want the step's permission denied to create role (42501)", err)
	}
	var applied bool
	if err := admin.Pool.QueryRow(ctx, `select exists (select from pg_catalog.pg_attribute
		where attrelid = 'read_role_probe'::regclass and attname = 'b' and not attisdropped)`).Scan(&applied); err != nil {
		t.Fatalf("read whether 20261228154400 ran: %v", err)
	}
	if applied {
		t.Fatal("the run applied 20261228154400 before it stopped, want the stop before any migration")
	}
	var absent bool
	if err := admin.Pool.QueryRow(ctx, "select not exists (select from pg_catalog.pg_roles where rolname = $1)", role).Scan(&absent); err != nil {
		t.Fatalf("read whether the read role %s stands: %v", role, err)
	}
	if !absent {
		t.Fatalf("the read role %s stands after a login without the right to make roles ran the step", role)
	}
}

func holdTheRoleCreate(t *testing.T, st *Store, role string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, st.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Rollback(context.Background()) })
	if _, err := held.Exec(ctx, "create role "+role+" nologin"); err != nil {
		t.Fatalf("make the read role %s in the holder's transaction: %v", role, err)
	}
	return held
}

// The role spans the server, so a runner of another database can be making it while this one's
// create waits on that transaction. Once it commits, the create fails as a duplicate (23505), and
// the runner takes the role it finds and applies the grant. The runner's clock is a fake one that
// the test never moves, so a create that waited out its lock_timeout would stop at the pause
// before its next attempt, and migrate would not return: the run ends only through the 23505.
func TestTheRunnerTakesTheReadRoleAnotherSessionMadeWhileItWaited(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openEmptyTestStore(t)
	role := readRoleOfItsOwn(t, st, "dispatch_reader_raced_")
	set, _ := restoredSet(role)
	if err := st.migrateThrough(ctx, set, readRoleMigration); err != nil {
		t.Fatalf("migrate through %d: %v", readRoleMigration, err)
	}
	underLocking(st, 30*time.Second)
	held := holdTheRoleCreate(t, st, role)
	migrated := make(chan error, 1)
	go func() { migrated <- st.migrate(ctx, set) }()
	lockWaitBegan(t, st, "transactionid", func() bool { return len(migrated) > 0 })
	if err := held.Commit(ctx); err != nil {
		t.Fatalf("commit the holder's role: %v", err)
	}
	if err := testwait.Receive(t, "migrate to return once the other session's role committed", migrated); err != nil {
		t.Fatalf("migrate after another session made the read role while the runner waited: %v", err)
	}
	requireTheProbeGrant(t, st, role)
}

// A create that waits out its lock_timeout behind another session's uncommitted create of the role
// is tried again after the runner's pause. That session rolls its create back, so the next attempt
// reads no role and makes it.
func TestTheRunnerTriesTheReadRoleAgainAfterItsWaitTimesOut(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openEmptyTestStore(t)
	role := readRoleOfItsOwn(t, st, "dispatch_reader_waited_")
	set, _ := restoredSet(role)
	if err := st.migrateThrough(ctx, set, readRoleMigration); err != nil {
		t.Fatalf("migrate through %d: %v", readRoleMigration, err)
	}
	fake := underLocking(st, shortLockTimeout)
	held := holdTheRoleCreate(t, st, role)
	migrated := make(chan error, 1)
	go func() { migrated <- st.migrate(ctx, set) }()
	pause := fake.Now().Add(retryPause(1))
	testwait.Until(t, "the runner to pause after its create of the read role timed out, or to return", func() (struct{}, bool) {
		return struct{}{}, len(migrated) > 0 || slices.ContainsFunc(fake.Armed(), pause.Equal)
	})
	if len(migrated) > 0 {
		t.Fatalf("migrate returned %v while another session held its create of the read role, want a pause and another attempt", <-migrated)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatalf("roll back the holder's create of the role: %v", err)
	}
	testwait.Until(t, "migrate to return after a later attempt", func() (struct{}, bool) {
		fake.Advance(retryPause(1))
		return struct{}{}, len(migrated) > 0
	})
	if err := <-migrated; err != nil {
		t.Fatalf("migrate after its create of the read role timed out: %v", err)
	}
	requireTheProbeGrant(t, st, role)
}

// A runner of another database can commit the role between this runner's read and its create,
// which then fails as the create of a role that exists (42710): the step takes the role, and its
// savepoint keeps the runner's transaction usable.
func TestMakingTheReadRoleThatAlreadyStandsKeepsTheTransaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openEmptyTestStore(t)
	role := readRoleOfItsOwn(t, st, "dispatch_reader_standing_")
	if _, err := st.Pool.Exec(ctx, "create role "+role+" nologin"); err != nil {
		t.Fatalf("make the read role %s: %v", role, err)
	}
	tx := readerTx(t, st)
	if err := makeReadRole(ctx, tx, role); err != nil {
		t.Fatalf("make the read role %s that stands: %v, want nil", role, err)
	}
	readerSQL(t, tx, "select 1")
}
