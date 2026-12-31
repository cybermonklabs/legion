package store

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const vectorUpdateTarget = "0.8.7"

type vectorState struct {
	Version   string
	Owner     string
	Commented int
}

func readVectorState(t *testing.T, s *Store) vectorState {
	t.Helper()
	var state vectorState
	if err := s.Pool.QueryRow(context.Background(), `
		select coalesce(e.extversion, ''), coalesce(e.extowner::regrole::text, ''),
		       (select count(*)
		          from pg_depend d
		          join pg_description c on c.classoid = d.classid and c.objoid = d.objid
		         where d.refclassid = 'pg_extension'::regclass and d.refobjid = e.oid and d.deptype = 'e')
		  from (select) one
		  left join pg_extension e on e.extname = 'vector'`).Scan(&state.Version, &state.Owner, &state.Commented); err != nil {
		t.Fatalf("read vector from pg_extension: %v", err)
	}
	return state
}

func requireVectorTarget(t *testing.T, s *Store) {
	t.Helper()
	var offered bool
	var latest string
	if err := s.Pool.QueryRow(context.Background(), `
		select exists (select from pg_available_extension_versions where name = 'vector' and version = $1),
		       coalesce((select default_version from pg_available_extensions where name = 'vector'), 'none')`,
		vectorUpdateTarget).Scan(&offered, &latest); err != nil {
		t.Fatalf("read the server's pgvector versions: %v", err)
	}
	if !offered {
		t.Fatalf("the test server offers no pgvector %s (its default version is %s), so the update of %d cannot be shown on it; the store's test servers offer %s", vectorUpdateTarget, latest, vectorUpdateVersion, vectorUpdateTarget)
	}
}

func requireSuperuser(t *testing.T, s *Store) {
	t.Helper()
	var superuser bool
	if err := s.Pool.QueryRow(context.Background(), `select rolsuper from pg_roles where rolname = current_user`).Scan(&superuser); err != nil {
		t.Fatalf("read whether the test login is a superuser: %v", err)
	}
	if !superuser {
		testdb.SkipOutsideCI(t, "the test login is no superuser, and only one writes pg_extension and pg_description, as this test stages a database")
	}
}

func recordVectorAt(t *testing.T, s *Store, version string) {
	t.Helper()
	if _, err := s.Pool.Exec(context.Background(), `
		delete from pg_description c
		 using pg_depend d
		 where c.classoid = d.classid and c.objoid = d.objid
		   and d.classid in ('pg_proc'::regclass, 'pg_type'::regclass, 'pg_operator'::regclass)
		   and d.refclassid = 'pg_extension'::regclass
		   and d.refobjid = (select oid from pg_extension where extname = 'vector')
		   and d.deptype = 'e'`); err != nil {
		t.Fatalf("delete the comments of vector's functions, types and operators: %v", err)
	}
	if _, err := s.Pool.Exec(context.Background(), `update pg_extension set extversion = $1 where extname = 'vector'`, version); err != nil {
		t.Fatalf("record vector at %s: %v", version, err)
	}
}

func runVectorMigration(t *testing.T, s *Store) {
	t.Helper()
	if applied, err := withTestDeadline(t, s).MigrateVersions(context.Background(), nil, []int{vectorUpdateVersion}); err != nil || len(applied) != 1 {
		t.Fatalf("run %d as a boot runs it: applied %v, %v", vectorUpdateVersion, applied, err)
	}
}

func requireVectorRecorded(t *testing.T, s *Store) {
	t.Helper()
	var recorded bool
	if err := s.Pool.QueryRow(context.Background(), `select exists (select from schema_migrations where version = $1)`, vectorUpdateVersion).Scan(&recorded); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if !recorded {
		t.Fatalf("the migrations ran and schema_migrations records no %d", vectorUpdateVersion)
	}
}

func requireRefused(t *testing.T, err error, code, want, what string) {
	t.Helper()
	refusal := ReadSQLState(err)
	if !refusal.Is(code) || !strings.Contains(refusal.PgError().Message, want) {
		t.Fatalf("%s answered %v; want SQLSTATE %s, %q", what, err, code, want)
	}
	t.Logf("%s: %s (SQLSTATE %s)", what, refusal.PgError().Message, refusal.PgError().Code)
}

const unguardedVectorUpdate = `alter extension vector update to '` + vectorUpdateTarget + `'`

func runUnguardedVectorUpdate(t *testing.T, s *Store) error {
	t.Helper()
	ctx := context.Background()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, unguardedVectorUpdate)
	return err
}

func TestTheVectorMigrationOnAVectorItsMigratingLoginOwns(t *testing.T) {
	t.Parallel()
	before := migrationBefore(t, vectorUpdateVersion)
	for _, row := range []struct {
		name    string
		version string
		updated bool
	}{
		{name: "at 0.8.5 it moves to 0.8.7", version: "0.8.5", updated: true},
		{name: "at 0.10.0 it stays", version: "0.10.0"},
		{name: "at 0.8.10 it stays", version: "0.8.10"},
		{name: "at 0.7.9, with no update path to 0.8.7, it stays", version: "0.7.9"},
		{name: "at a version that is not three numbers it stays", version: "0.8.5rc1"},
		{name: "with no vector there is none after it"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := openMigratedTestStore(t, before)
			requireSuperuser(t, s)
			requireVectorTarget(t, s)
			created := readVectorState(t, s)
			var login string
			if err := s.Pool.QueryRow(context.Background(), `select current_user::text`).Scan(&login); err != nil {
				t.Fatal(err)
			}
			if created.Version != vectorUpdateTarget || created.Owner != login || created.Commented == 0 {
				t.Fatalf("the migrations through %d left vector %+v; want %s, owned by the test login %s, its objects commented", before, created, vectorUpdateTarget, login)
			}
			if row.version == "" {
				if _, err := s.Pool.Exec(context.Background(), `drop extension vector cascade`); err != nil {
					t.Fatalf("drop vector: %v", err)
				}
			} else {
				recordVectorAt(t, s, row.version)
			}
			staged := readVectorState(t, s)
			runVectorMigration(t, s)
			requireVectorRecorded(t, s)
			after := readVectorState(t, s)
			want := staged
			if row.updated {
				want = created
			}
			if after != want {
				t.Fatalf("vector was %+v before %d, and is %+v after it; want %+v", staged, vectorUpdateVersion, after, want)
			}
			t.Logf("vector was %+v before %d and is %+v after it", staged, vectorUpdateVersion, after)
		})
	}
}

func TestABaselineMovesAnOlderVectorItsLoginOwns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	migrations, err := EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	newest := newestBaseline(t, migrations)
	s := openEmptyTestStore(t)
	requireSuperuser(t, s)
	requireVectorTarget(t, s)
	if _, err := s.Pool.Exec(ctx, `create extension vector`); err != nil {
		t.Fatalf("create vector: %v", err)
	}
	created := readVectorState(t, s)
	if created.Version != vectorUpdateTarget || created.Commented == 0 {
		t.Fatalf("the server created vector %+v; want %s, its objects commented", created, vectorUpdateTarget)
	}
	recordVectorAt(t, s, "0.8.5")
	runs := countBaselineRuns(s)
	if err := s.MigrateThrough(ctx, newest.Version); err != nil {
		t.Fatalf("migrate through %s: %v", newest.Name, err)
	}
	if *runs != 1 {
		t.Fatalf("the migration through %s ran a baseline %d times, want once: without it this test shows only what the ordinary files do", newest.Name, *runs)
	}
	requireVectorRecorded(t, s)
	if after := readVectorState(t, s); after != created {
		t.Fatalf("an empty database that held vector 0.8.5 holds %+v after %s; want %+v, as the whole set leaves it", after, newest.Name, created)
	}
}

func TestTheVectorMigrationLeavesAVectorAnotherRoleOwns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := migrationBefore(t, vectorUpdateVersion)
	s := openMigratedTestStore(t, before)
	requireVectorTarget(t, s)
	created := readVectorState(t, s)
	if created.Version != vectorUpdateTarget {
		t.Fatalf("the migrations through %d left vector %+v; want %s", before, created, vectorUpdateTarget)
	}
	login := "vector_update_" + randomDatabaseSuffix(t)
	password := randomDatabaseSuffix(t)
	if _, err := s.Pool.Exec(ctx, "create role "+login+" login password '"+password+"'"); err != nil {
		if ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			testdb.SkipOutsideCI(t, "the test server's login cannot create the login this test migrates as (it needs CREATEROLE or superuser): %v", err)
		}
		t.Fatalf("create the migrating login: %v", err)
	}
	t.Cleanup(func() { dropRoleAfterTestDatabase(t, s, login) })
	if _, err := s.Pool.Exec(ctx, fmt.Sprintf(`
		grant usage, create on schema public to %[1]s;
		grant select, insert, update on schema_migrations to %[1]s`, login)); err != nil {
		t.Fatalf("grant the migrating login schema_migrations: %v", err)
	}
	if created.Owner == login {
		t.Fatalf("vector is owned by %s, the login this test migrates as; want another role", login)
	}
	server := adminDatabaseURL(t)
	server.User = url.UserPassword(login, password)
	server.Path = "/" + s.Pool.Config().ConnConfig.Database
	migrating, err := Open(ctx, server.String())
	if err != nil {
		t.Fatalf("open the database as %s: %v", login, err)
	}
	t.Cleanup(migrating.Pool.Close)
	var superuser bool
	if err := migrating.Pool.QueryRow(ctx, `select rolsuper from pg_roles where rolname = current_user`).Scan(&superuser); err != nil || superuser {
		t.Fatalf("%s reads as a superuser (%t, %v); want a login that is none", login, superuser, err)
	}
	requireRefused(t, runUnguardedVectorUpdate(t, migrating), pgerrcode.InsufficientPrivilege, "must be owner of extension vector",
		fmt.Sprintf("the unguarded update, run as %s on a vector %s owns", login, created.Owner))
	runVectorMigration(t, migrating)
	requireVectorRecorded(t, s)
	if after := readVectorState(t, s); after != created {
		t.Fatalf("vector was %+v before %d ran as %s, and is %+v after it; want it unchanged", created, vectorUpdateVersion, login, after)
	}
	t.Logf("%d ran as %s and left vector %+v", vectorUpdateVersion, login, created)
}

func TestTheVectorMigrationLeavesVectorOnAServerWithoutTheTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := migrationBefore(t, vectorUpdateVersion)
	s := openMigratedTestStore(t, before)
	requireSuperuser(t, s)
	recordVectorAt(t, s, "0.8.5")
	staged := readVectorState(t, s)
	var dataDirectory string
	if err := s.Pool.QueryRow(ctx, `select current_setting('data_directory')`).Scan(&dataDirectory); err != nil {
		t.Fatal(err)
	}
	directory := dataDirectory + "/vector_update_test_" + randomDatabaseSuffix(t)
	if strings.ContainsAny(directory, `'\`) {
		t.Fatalf("the server's data directory %q holds a quote or a backslash, which the commands below cannot carry", dataDirectory)
	}
	if _, err := s.Pool.Exec(ctx, `copy (select 1) to program 'cat > /dev/null && mkdir -p ''`+directory+`/extension'''`); err != nil {
		t.Fatalf("make the directory %s on the server: %v", directory, err)
	}
	t.Cleanup(func() {
		if _, err := s.Pool.Exec(context.Background(), `copy (select 1) to program 'cat > /dev/null && rm -rf ''`+directory+`'''`); err != nil {
			t.Errorf("remove the directory %s from the server: %v", directory, err)
		}
	})
	database := s.Pool.Config().ConnConfig.Database
	if _, err := s.Pool.Exec(ctx, `
		copy (values ('default_version = ''0.8.6'''), ('module_pathname = ''$libdir/vector'''), ('relocatable = true'))
		  to '`+directory+`/extension/vector.control';
		copy (select 1 where false) to '`+directory+`/extension/vector--0.8.6.sql';
		alter database `+database+` set extension_control_path = '`+directory+`'`); err != nil {
		t.Fatalf("give the database a pgvector that stops at 0.8.6: %v", err)
	}
	server := adminDatabaseURL(t)
	server.Path = "/" + database
	older, err := Open(ctx, server.String())
	if err != nil {
		t.Fatalf("open the database again, so its sessions read its extension_control_path: %v", err)
	}
	t.Cleanup(older.Pool.Close)
	var offered bool
	var latest string
	if err := older.Pool.QueryRow(ctx, `
		select exists (select from pg_available_extension_versions where name = 'vector' and version = $1),
		       coalesce((select default_version from pg_available_extensions where name = 'vector'), 'none')`,
		vectorUpdateTarget).Scan(&offered, &latest); err != nil {
		t.Fatal(err)
	}
	if offered || latest != "0.8.6" {
		t.Fatalf("with extension_control_path naming %s, the database's default vector is %s and it offers %s: %t; want the default 0.8.6 and no %s", directory, latest, vectorUpdateTarget, offered, vectorUpdateTarget)
	}
	requireRefused(t, runUnguardedVectorUpdate(t, older), pgerrcode.InvalidParameterValue, `no update path from version "0.8.5" to version "0.8.7"`,
		"the unguarded update, on a server that offers vector up to 0.8.6")
	runVectorMigration(t, older)
	requireVectorRecorded(t, s)
	if after := readVectorState(t, s); after != staged {
		t.Fatalf("vector was %+v before %d, and is %+v after it; want it unchanged", staged, vectorUpdateVersion, after)
	}
	t.Logf("on a server whose pgvector stops at 0.8.6, %d left vector %+v", vectorUpdateVersion, staged)
}

func TestDroppingATestDatabaseRemovesItsRoleDespiteDependentObjects(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	admin := adminDatabaseURL(t)
	checkDatabase := testdb.DatabaseOn(t, admin.String(), "", "dispatch_role_check")
	var role, database string
	t.Cleanup(func() {
		if role == "" {
			return
		}
		config, err := ConnConfig(checkDatabase)
		if err != nil {
			t.Error("configure the surviving database connection")
			return
		}
		connection, err := pgx.ConnectConfig(context.Background(), config)
		if err != nil {
			t.Errorf("connect to the surviving database: %v", err)
			return
		}
		defer connection.Close(context.Background())
		var left bool
		if err := connection.QueryRow(context.Background(),
			`select exists (select from pg_roles where rolname = $1)`, role).Scan(&left); err != nil {
			t.Errorf("look for the test role after database teardown: %v", err)
		} else if left {
			t.Errorf("role %s outlived its test database and dependent objects", role)
		}
		if database != "" {
			if _, err := connection.Exec(context.Background(), "drop database if exists "+database+" with (force)"); err != nil {
				t.Errorf("remove the test database after a cleanup failure: %v", err)
			}
		}
		if _, err := connection.Exec(context.Background(), "drop role if exists "+role); err != nil {
			t.Errorf("remove the test role after checking its absence: %v", err)
		}
	})
	s := openEmptyTestStore(t)
	requireSuperuser(t, s)
	database = s.Pool.Config().ConnConfig.Database
	name := "dependent_role_" + randomDatabaseSuffix(t)
	if _, err := s.Pool.Exec(ctx, "create role "+name); err != nil {
		t.Fatalf("create the test role: %v", err)
	}
	role = name
	t.Cleanup(func() { dropRoleAfterTestDatabase(t, s, role) })
	if _, err := s.Pool.Exec(ctx, fmt.Sprintf(`
		grant create on schema public to %[1]s;
		set role %[1]s;
		create table public.role_owned (id int);
		reset role;
		create view public.login_owned as select id from public.role_owned`, role)); err != nil {
		t.Fatalf("give the test role an object with a login-owned dependent: %v", err)
	}
	for _, statement := range []string{"drop owned by " + role, "drop role " + role} {
		if _, err := s.Pool.Exec(ctx, statement); !ReadSQLState(err).Is(pgerrcode.DependentObjectsStillExist) {
			t.Fatalf("%s returned %v, want dependent objects to prevent early cleanup", statement, err)
		}
	}
}

func dropRoleAfterTestDatabase(t *testing.T, s *Store, role string) {
	t.Helper()
	ctx := context.Background()
	database := s.Pool.Config().ConnConfig.Database
	exec := s.Pool.Exec
	dropped := false
	config := s.Pool.Config().ConnConfig.Copy()
	config.Database = "postgres"
	if admin, err := pgx.ConnectConfig(ctx, config); err != nil {
		t.Errorf("connect to the test server's postgres database to drop the database %s and then the role %s: %v", database, role, err)
	} else {
		t.Cleanup(func() {
			if err := admin.Close(ctx); err != nil {
				t.Errorf("close the test server's postgres database connection: %v", err)
			}
		})
		exec = admin.Exec
		statement := "drop database if exists " + database + " with (force)"
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Errorf("%s: %v", statement, err)
		} else {
			dropped = true
		}
	}
	if !dropped {
		if _, err := s.Pool.Exec(ctx, "drop owned by "+role); err != nil {
			t.Errorf("drop owned by %s: %v", role, err)
		}
	}
	statement := "drop role if exists " + role
	if _, err := exec(ctx, statement); err != nil {
		t.Errorf("%s: %v", statement, err)
	}
}
