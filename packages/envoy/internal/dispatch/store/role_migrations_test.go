package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// roleMigrations are the versions of the two migrations that make the roles row security names:
// dispatch_app, which a request runs as, and dispatch_row_limited, which the read login is held by.
var roleMigrations = []int{20261216193500, 20261216193501}

// The two role migrations run as a login that owns the database and holds neither CREATEROLE nor
// SUPERUSER, once both roles exist and the login may set dispatch_app: what envoy-infra's
// aws:Dispatch bootstrap leaves (infra/aws/dispatch_bootstrap.sh.tmpl). Postgres checks CREATEROLE
// before it checks whether a role exists, so a `create role` of a role that exists fails for such
// a login, and so does a grant of dispatch_app by a login without the ADMIN option on it. The
// database is empty, so the grants on every table and sequence of schema public reach nothing the
// login does not own.
//
// The login is a role of the test's own, made the database's owner, so it owns schema public
// through pg_database_owner as the bootstrap's login does; one connection takes it with `set role`
// and applies each migration's text, read from migrationFiles. Under that role, a `create role` of
// another name must first fail with SQLSTATE 42501, so the test cannot pass because the role can
// make roles. Roles span the cluster: dispatch_app and dispatch_row_limited are made only where
// missing, with the bootstrap's attributes, and the test's role is dropped after its database
// (dropRoleAfterTestDatabase). A test server's login that cannot make the role, grant it
// dispatch_app or give it the database skips the test, and fails it on GitHub Actions
// (testdb.SkipOutsideCI).
func TestTheRoleMigrationsRunAsALoginWithoutCreateRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	login := "rls_nocreaterole_" + randomDatabaseSuffix(t)
	asAdmin := func(what, statement string) {
		t.Helper()
		if _, err := s.Pool.Exec(ctx, statement); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "42501" {
				testdb.SkipOutsideCI(t, "the test server's login cannot %s: %v", what, err)
			}
			t.Fatalf("%s: %v", what, err)
		}
	}
	asAdmin("create the role the migrations run as", "create role "+login+" nologin nocreaterole nosuperuser")
	t.Cleanup(func() { dropRoleAfterTestDatabase(t, s, login) })
	asAdmin("make dispatch_app where it is missing", `do $$
		begin
			if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_app') then
				create role dispatch_app nologin nobypassrls noinherit;
			end if;
		exception
			when duplicate_object or unique_violation then
				null;
		end
		$$`)
	asAdmin("make dispatch_row_limited where it is missing", `do $$
		begin
			if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_row_limited') then
				create role dispatch_row_limited nologin;
			end if;
		exception
			when duplicate_object or unique_violation then
				null;
		end
		$$`)
	asAdmin("grant dispatch_app to the role the migrations run as", "grant dispatch_app to "+login+" with set true, inherit false")
	// SET lets this login give the database to the role and take the role below; INHERIT lets the
	// cleanup drop what the role owns where the database's drop fails.
	asAdmin("take the role the migrations run as", "grant "+login+" to current_user with set true, inherit true")
	asAdmin("give the database to the role the migrations run as",
		"alter database "+pgx.Identifier{s.Pool.Config().ConnConfig.Database}.Sanitize()+" owner to "+login)

	conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "set role "+login); err != nil {
		t.Fatalf("set role %s: %v", login, err)
	}
	scratch := "rls_scratch_" + randomDatabaseSuffix(t)
	_, err = conn.Exec(ctx, "create role "+scratch+" nologin")
	if err == nil {
		t.Cleanup(func() {
			if _, err := s.Pool.Exec(context.Background(), "drop role if exists "+scratch); err != nil {
				t.Errorf("drop role %s: %v", scratch, err)
			}
		})
		t.Fatalf("control: role %s made the role %s, so it can make roles, and the migrations' run as it cannot show they need no CREATEROLE", login, scratch)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("control: create role %s as %s = %v, want SQLSTATE 42501 (no CREATEROLE)", scratch, login, err)
	}

	for _, version := range roleMigrations {
		text, err := MigrationText(version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, text); err != nil {
			t.Fatalf("migration %d as %s, which owns the database and lacks CREATEROLE, once both roles exist and it may set dispatch_app: %v", version, login, err)
		}
	}
}
