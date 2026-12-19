package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// requestRole is the role the request pool runs as, written out rather than read from RequestRole,
// so a change of the constant fails these rows.
const requestRole = "dispatch_app"

// The viewers of the request pool's rows. seesPublic is an open viewer with a session of its own in
// a deployment that holds a private project it does not see; seesBoth sees every project and has
// no session. Neither reads every row (model.Viewer.ReadsEveryRow), since a project is private.
var (
	seesBoth   = model.Viewer{Person: "bob@example.com", Open: true, Sees: []string{"PRIV", "PUB"}, AnyPrivate: true, EveryProject: true}
	seesPublic = model.Viewer{Person: "carol@example.com", Session: "ses_carol", Open: true, Sees: []string{"PUB"}, AnyPrivate: true, Hidden: []string{"PRIV"}}
)

// ownerRuleOfTheRows is the owner rule the request pool's rows run AsOwner and AsOwnerIn under,
// on contexts that carry no owner rules, so none is checked.
const ownerRuleOfTheRows OwnerRule = "request-pool-rows"

// unsetReading is what viewerReadingColumns reads for a reader of the viewer's person or session
// that answers null.
const unsetReading = "<unset>"

// viewerReadingColumns reads the role a statement runs as and every reader of the viewer's
// settings (migration 20261216193502_viewer_functions), a null person or session as unsetReading.
const viewerReadingColumns = `current_user::text, dispatch_viewer_projects(), coalesce(dispatch_viewer_person(), '` + unsetReading + `'), ` +
	`dispatch_viewer_open(), coalesce(dispatch_viewer_session(), '` + unsetReading + `'), dispatch_viewer_hidden(), dispatch_viewer_every_project()`

// viewerReadings is the one row of viewerReadingColumns (viewerReading.scan).
const viewerReadings = `select ` + viewerReadingColumns

// viewerReadingsMatch answers one row where the statement reads $1 to $7 (viewerReading.args) as
// viewerReadingColumns, and none otherwise: how a row checks Exec, which answers no row.
const viewerReadingsMatch = `select 1 where (` + viewerReadingColumns + `) = ($1::text, $2::text[], $3::text, $4::boolean, $5::text, $6::text[], $7::boolean)`

// viewerReading is one reading of viewerReadingColumns.
type viewerReading struct {
	user, person, session string
	projects, hidden      []string
	open, everyProject    bool
}

// readingUnder is what viewerReadingColumns reads in a transaction that runs as user under
// viewer's settings: model.Viewer{} is what each reader answers where no setting is sent.
func readingUnder(user string, viewer model.Viewer) viewerReading {
	person, session := viewer.Person, viewer.Session
	if person == "" {
		person = unsetReading
	}
	if session == "" {
		session = unsetReading
	}
	return viewerReading{
		user: user, person: person, session: session,
		projects: append([]string{}, viewer.Sees...), hidden: append([]string{}, viewer.Hidden...),
		open: viewer.Open, everyProject: viewer.EveryProject,
	}
}

func (r *viewerReading) scan(row pgx.Row) error {
	return row.Scan(&r.user, &r.projects, &r.person, &r.open, &r.session, &r.hidden, &r.everyProject)
}

// args is the reading as viewerReadingsMatch's arguments.
func (r viewerReading) args() []any {
	return []any{r.user, r.projects, r.person, r.open, r.session, r.hidden, r.everyProject}
}

func (r viewerReading) equal(other viewerReading) bool {
	return r.user == other.user && r.person == other.person && r.session == other.session && r.open == other.open &&
		r.everyProject == other.everyProject && slices.Equal(r.projects, other.projects) && slices.Equal(r.hidden, other.hidden)
}

// readingOfRows is the one reading rows answer, the rows closed.
func readingOfRows(rows pgx.Rows, err error) (viewerReading, error) {
	var reading viewerReading
	if err != nil {
		return reading, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return reading, err
		}
		return reading, pgx.ErrNoRows
	}
	if err := reading.scan(rows); err != nil {
		return reading, err
	}
	rows.Close()
	return reading, rows.Err()
}

// bareRequestConnection is one connection opened from the request pool's own configuration, with
// the role its startup message sets and no viewer setting: what a statement sent past the pool's
// wrapper would run on. It is released, and its pool closed, when t ends.
func bareRequestConnection(t *testing.T, ctx context.Context, request *Pool) *pgxpool.Conn {
	t.Helper()
	config := request.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool from the request pool's configuration: %v", err)
	}
	t.Cleanup(pool.Close)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("open a connection from the request pool's configuration: %v", err)
	}
	t.Cleanup(conn.Release)
	return conn
}

// tracedPools opens a system pool of one connection on system's database whose every statement
// and batch trips records, and a request pool beside it (OpenRequestPoolForTest), which copies the
// tracer and holds one connection too, so each statement a row sends takes the one connection the
// row reads. Both close when t ends.
func tracedPools(t *testing.T, ctx context.Context, system *Store) (*tracedRoundTrips, *Pool, *Pool) {
	t.Helper()
	trips := &tracedRoundTrips{}
	config := system.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	config.ConnConfig.Tracer = trips
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a traced system pool of one connection: %v", err)
	}
	traced := NewPool(opened)
	t.Cleanup(traced.Close)
	request, err := OpenRequestPoolForTest(ctx, traced)
	if err != nil {
		t.Fatalf("open a request pool beside the traced system pool: %v", err)
	}
	t.Cleanup(request.Close)
	return trips, traced, request
}

// scratchRole creates, for one row, a NOLOGIN role with attributes (superuser, bypassrls, or none)
// and grants it to the test's login with SET and INHERIT (INHERIT, which `drop owned by` needs),
// and when the row ends drops what it owns and is granted in the test's database, then the role:
// a role spans the cluster. A login that may not create such a role skips the row, and fails it
// on GitHub Actions, whose server logs in as a superuser (testdb.SkipOutsideCI).
func scratchRole(t *testing.T, ctx context.Context, s *Store, prefix, attributes string) string {
	t.Helper()
	role := prefix + "_" + randomDatabaseSuffix(t)
	if _, err := s.Pool.Exec(ctx, "create role "+role+" nologin "+attributes); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42501" {
			testdb.SkipOutsideCI(t, "the test server's login may not create a NOLOGIN role %q (it needs CREATEROLE, and a superuser for SUPERUSER or BYPASSRLS): %v", attributes, err)
		}
		t.Fatalf("create the role %s: %v", role, err)
	}
	t.Cleanup(func() {
		if _, err := s.Pool.Exec(context.Background(), "drop owned by "+role); err != nil {
			t.Errorf("drop what the role %s owns and is granted: %v", role, err)
		}
		if _, err := s.Pool.Exec(context.Background(), "drop role "+role); err != nil {
			t.Errorf("drop the role %s: %v", role, err)
		}
	})
	if _, err := s.Pool.Exec(ctx, "grant "+role+" to current_user with set true, inherit true"); err != nil {
		t.Fatalf("grant the role %s to the test's login: %v", role, err)
	}
	return role
}

// The request pool runs every statement as dispatch_app, a role that is no superuser, not
// BYPASSRLS and owns no relation, under the viewer the context carries, in a transaction of its own
// that sends the viewer's settings first; it refuses a statement with neither a viewer nor the
// system-work mark, and every connection, copy and side pool; a connection with no setting reads
// each reader of the viewer at its fail-closed default; the system pool, its side pools and every
// copy of its configuration run as the owner; boot refuses a role under which row security would
// not hold; BeginViewed runs as dispatch_app under the viewer it is given; and AsOwner switches to
// the owner for a rule and back. Each row is one subtest; the rows share one database, and each
// row's own writes name keys no other row reads.
func TestRequestPoolRunsAsNoBypassRLSRoleAndFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	var login string
	if err := system.Pool.QueryRow(ctx, `select session_user::text`).Scan(&login); err != nil {
		t.Fatalf("read the test's login: %v", err)
	}
	for _, seed := range []string{
		`insert into projects (key, name, default_assignee) values ('PUB', 'PUB', 'alice@example.com')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('PUB-1', 'PUB', 1, 'The issue of PUB', '{"kind":"user","id":"alice@example.com"}', 'm')`,
	} {
		if _, err := system.Pool.Exec(ctx, seed); err != nil {
			t.Fatalf("seed the project and its issue: %v", err)
		}
	}
	request, err := OpenRequestPool(ctx, system.Pool)
	if err != nil {
		t.Fatalf("open the request pool beside the system pool: %v", err)
	}
	t.Cleanup(request.Close)
	owner := readingUnder(login, model.Viewer{})

	t.Run("the_request_role_is_dispatch_app_no_superuser_no_bypassrls_no_login_owning_nothing", func(t *testing.T) {
		var superuser, bypassRLS, canLogin bool
		var owned int
		err := system.Pool.QueryRow(ctx, `
			select r.rolsuper, r.rolbypassrls, r.rolcanlogin,
				(select count(*) from pg_class c where c.relowner = r.oid and c.relnamespace = 'public'::regnamespace)
			from pg_roles r where r.rolname = $1`, requestRole).Scan(&superuser, &bypassRLS, &canLogin, &owned)
		if errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("the cluster holds no role %s after the migrations", requestRole)
		}
		if err != nil {
			t.Fatalf("read the role %s: %v", requestRole, err)
		}
		if superuser || bypassRLS || canLogin || owned != 0 {
			t.Errorf("%s: superuser %t, bypassrls %t, login %t, owns %d relations of schema public; want a NOLOGIN NOBYPASSRLS role that is no superuser and owns nothing",
				requestRole, superuser, bypassRLS, canLogin, owned)
		}
	})

	t.Run("the_migrating_login_may_set_the_role", func(t *testing.T) {
		var maySet bool
		if err := system.Pool.QueryRow(ctx, `select pg_has_role(current_user, $1, 'SET')`, requestRole).Scan(&maySet); err != nil {
			t.Fatalf("read whether the login may set role %s: %v", requestRole, err)
		}
		if !maySet {
			t.Fatalf("the migrating login %s may not SET ROLE %s", login, requestRole)
		}
		tx, err := system.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		var user string
		if err := tx.QueryRow(ctx, `select set_config('role', $1, true), current_user::text`, requestRole).Scan(nil, &user); err != nil {
			t.Fatalf("set role %s: %v", requestRole, err)
		}
		if user != requestRole {
			t.Errorf("after set_config('role', %q, true) current_user is %s", requestRole, user)
		}
	})

	t.Run("the_request_role_may_use_schema_public", func(t *testing.T) {
		var usage bool
		if err := system.Pool.QueryRow(ctx, `select has_schema_privilege($1, 'public', 'USAGE')`, requestRole).Scan(&usage); err != nil {
			t.Fatalf("read %s's privileges on schema public: %v", requestRole, err)
		}
		if !usage {
			t.Errorf("%s holds no USAGE on schema public", requestRole)
		}
	})

	t.Run("a_bare_request_connection_runs_as_dispatch_app_with_utc_scans", func(t *testing.T) {
		if !request.IsRequest() {
			t.Error("the pool OpenRequestPool opened is no request pool (IsRequest)")
		}
		if system.Pool.IsRequest() {
			t.Error("the system pool reads as a request pool (IsRequest)")
		}
		conn := bareRequestConnection(t, ctx, request)
		var user, session string
		var now time.Time
		if err := conn.QueryRow(ctx, `select current_user::text, session_user::text, now()`).Scan(&user, &session, &now); err != nil {
			t.Fatalf("read the bare connection's role: %v", err)
		}
		if user != requestRole || session != login {
			t.Errorf("a connection of the request pool runs as %s with session user %s, want %s with session user %s", user, session, requestRole, login)
		}
		if now.Location() != time.UTC {
			t.Errorf("a connection of the request pool scans a timestamptz in %s, want %s (scanTimestampsInUTC)", now.Location(), time.UTC)
		}
	})

	t.Run("the_open_reads_the_role_its_connections_run_as", func(t *testing.T) {
		want := RequestRoleFacts{Name: requestRole}
		if facts, ok := request.RequestRole(); !ok || facts != want {
			t.Errorf("the request pool's RequestRole is %+v, %t, want %+v, true", facts, ok, want)
		}
		if facts, ok := system.Pool.RequestRole(); !ok || facts != want {
			t.Errorf("the system pool's RequestRole, with a request pool open beside it, is %+v, %t, want %+v, true", facts, ok, want)
		}
		ownerPool, err := OpenRequestPoolAsOwnerForTest(ctx, system.Pool)
		if err != nil {
			t.Fatalf("open the owner's request pool: %v", err)
		}
		if facts, ok := ownerPool.RequestRole(); ok {
			t.Errorf("the owner's request pool, which reads no role, answers RequestRole %+v", facts)
		}
		ownerPool.Close()
		if facts, ok := system.Pool.RequestRole(); !ok || facts != want {
			t.Errorf("after the owner's request pool closed, the system pool's RequestRole is %+v, %t, want the open request pool's %+v, true", facts, ok, want)
		}
		// A system pool of its own: none open beside it, then one, then none again.
		config := system.Pool.Config()
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		opened, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatalf("open a second system pool: %v", err)
		}
		alone := NewPool(opened)
		defer alone.Close()
		if facts, ok := alone.RequestRole(); ok {
			t.Errorf("a system pool with no request pool beside it answers RequestRole %+v", facts)
		}
		beside, err := OpenRequestPoolForTest(ctx, alone)
		if err != nil {
			t.Fatalf("open a request pool beside the second system pool: %v", err)
		}
		if facts, ok := alone.RequestRole(); !ok || facts != want {
			t.Errorf("the second system pool's RequestRole is %+v, %t, want %+v, true", facts, ok, want)
		}
		beside.Close()
		if facts, ok := alone.RequestRole(); ok {
			t.Errorf("once its one request pool closed, the second system pool answers RequestRole %+v", facts)
		}
	})

	t.Run("side_pools_the_registry_and_reopened_pools_run_as_the_owner", func(t *testing.T) {
		runsAsOwner := func(what string, q interface {
			QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
		}) {
			t.Helper()
			var user string
			if err := q.QueryRow(ctx, `select current_user::text`).Scan(&user); err != nil {
				t.Fatalf("%s: read current_user: %v", what, err)
			}
			if user != login {
				t.Errorf("%s runs as %s, want the owner %s", what, user, login)
			}
		}
		runsAsOwner("the system pool", system.Pool)
		for name, open := range map[string]func() (*pgxpool.Pool, error){
			"Rooms": system.Pool.Rooms, "RoomAppends": system.Pool.RoomAppends, "Compaction": system.Pool.Compaction, "Horizon": system.Pool.Horizon,
		} {
			pool, err := open()
			if err != nil {
				t.Fatalf("the system pool's %s: %v", name, err)
			}
			runsAsOwner("the system pool's "+name, pool)
		}
		for name, open := range map[string]func() (*Pool, error){"Outbox": system.Pool.Outbox, "TextTrees": system.Pool.TextTrees} {
			pool, err := open()
			if err != nil {
				t.Fatalf("the system pool's %s: %v", name, err)
			}
			runsAsOwner("the system pool's "+name, pool)
		}
		callers, err := system.Pool.Leases()
		if err != nil {
			t.Fatalf("the system pool's Leases: %v", err)
		}
		leases, err := callers.For("request pool row: the lease pool's role")
		if err != nil {
			t.Fatalf("reserve a lease connection: %v", err)
		}
		leased, err := leases.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a lease connection: %v", err)
		}
		runsAsOwner("the system pool's Leases", leased)
		leased.Release()
		listener, err := system.Pool.Listener(ctx)
		if err != nil {
			t.Fatalf("the system pool's Listener: %v", err)
		}
		defer listener.Close(ctx)
		runsAsOwner("the system pool's Listener", listener)
		dedicated, err := system.Pool.Dedicated(ctx, "dispatch-request-pool-row")
		if err != nil {
			t.Fatalf("the system pool's Dedicated: %v", err)
		}
		defer dedicated.Close(ctx)
		runsAsOwner("the system pool's Dedicated", dedicated)
		// processes.Register and storetest.Reopened each open a pool of their own from the system
		// pool's configuration (Pool.Config), as this does.
		config := system.Pool.Config()
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		copied, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatalf("open a pool from the system pool's configuration: %v", err)
		}
		defer copied.Close()
		runsAsOwner("a pool opened from the system pool's configuration (processes.Register, storetest.Reopened)", copied)
	})

	t.Run("migrations_run_on_the_system_pool_alone", func(t *testing.T) {
		if err := (&Store{Pool: request}).Migrate(ctx); !errors.Is(err, ErrRequestPoolRefuses) {
			t.Errorf("Migrate on the request store answered %v, want the request pool's refusal (ErrRequestPoolRefuses): migrations take a connection of their own, which the request pool hands out to no one", err)
		}
		if err := system.Migrate(ctx); err != nil {
			t.Fatalf("Migrate on the system store: %v", err)
		}
		var reading viewerReading
		if err := reading.scan(request.QueryRow(WithViewer(ctx, seesPublic), viewerReadings)); err != nil {
			t.Fatalf("read on the request pool after the system pool migrated: %v", err)
		}
		if want := readingUnder(requestRole, seesPublic); !reading.equal(want) {
			t.Errorf("after Migrate on the system pool, a request-pool read reads %+v, want %+v", reading, want)
		}
	})

	t.Run("boot_refuses_a_superuser_role", func(t *testing.T) {
		clean := RequestRoleFacts{Name: requestRole}
		if err := checkRequestRole(clean); err != nil {
			t.Errorf("checkRequestRole refuses %+v, the facts of dispatch_app as the migration makes it: %v", clean, err)
		}
		facts := clean
		facts.Superuser = true
		if err := checkRequestRole(facts); err == nil || !strings.Contains(strings.ToLower(err.Error()), "superuser") {
			t.Errorf("checkRequestRole(%+v) = %v, want a refusal that names the superuser", facts, err)
		}
		role := scratchRole(t, ctx, system, "rls_boot_superuser", "superuser")
		conn := connectForTest(t, ctx, system)
		if _, err := conn.Exec(ctx, "set role "+role); err != nil {
			t.Fatalf("set role %s: %v", role, err)
		}
		read, err := readRequestRoleFacts(ctx, conn)
		if err != nil {
			t.Fatalf("read the facts of %s: %v", role, err)
		}
		if read.Name != role || !read.Superuser {
			t.Errorf("the facts of %s read %+v, want its name and superuser", role, read)
		}
		if err := checkRequestRole(read); err == nil || !strings.Contains(strings.ToLower(err.Error()), "superuser") {
			t.Errorf("boot over %s answered %v, want a refusal that names the superuser", role, err)
		}
	})

	t.Run("boot_refuses_a_bypassrls_role", func(t *testing.T) {
		facts := RequestRoleFacts{Name: requestRole, BypassRLS: true}
		if err := checkRequestRole(facts); err == nil || !strings.Contains(strings.ToLower(err.Error()), "bypassrls") {
			t.Errorf("checkRequestRole(%+v) = %v, want a refusal that names BYPASSRLS", facts, err)
		}
		role := scratchRole(t, ctx, system, "rls_boot_bypassrls", "bypassrls")
		conn := connectForTest(t, ctx, system)
		if _, err := conn.Exec(ctx, "set role "+role); err != nil {
			t.Fatalf("set role %s: %v", role, err)
		}
		read, err := readRequestRoleFacts(ctx, conn)
		if err != nil {
			t.Fatalf("read the facts of %s: %v", role, err)
		}
		if read.Name != role || !read.BypassRLS || read.Superuser {
			t.Errorf("the facts of %s read %+v, want its name and BYPASSRLS, no superuser", role, read)
		}
		if err := checkRequestRole(read); err == nil || !strings.Contains(strings.ToLower(err.Error()), "bypassrls") {
			t.Errorf("boot over %s answered %v, want a refusal that names BYPASSRLS", role, err)
		}
	})

	t.Run("boot_refuses_a_role_that_owns_a_table", func(t *testing.T) {
		facts := RequestRoleFacts{Name: requestRole, TablesOwned: 1}
		if err := checkRequestRole(facts); err == nil || !strings.Contains(strings.ToLower(err.Error()), "owns") {
			t.Errorf("checkRequestRole(%+v) = %v, want a refusal that names the relation it owns", facts, err)
		}
		other := RequestRoleFacts{Name: "postgres"}
		if err := checkRequestRole(other); err == nil || !strings.Contains(err.Error(), "postgres") {
			t.Errorf("checkRequestRole(%+v) = %v, want a refusal that names the role it runs as", other, err)
		}
		// A NOLOGIN role made to own a scratch table.
		role := scratchRole(t, ctx, system, "rls_boot_owner", "")
		if _, err := system.Pool.Exec(ctx, "grant create on schema public to "+role); err != nil {
			t.Fatalf("let %s create a table: %v", role, err)
		}
		conn := connectForTest(t, ctx, system)
		if _, err := conn.Exec(ctx, "set role "+role+"; create table rls_owned_scratch_"+randomDatabaseSuffix(t)+" (id int)"); err != nil {
			t.Fatalf("make a table %s owns: %v", role, err)
		}
		read, err := readRequestRoleFacts(ctx, conn)
		if err != nil {
			t.Fatalf("read the facts of %s: %v", role, err)
		}
		if read.Name != role || read.TablesOwned == 0 || read.Superuser || read.BypassRLS {
			t.Errorf("the facts of %s read %+v, want its name and a table it owns, no superuser, no BYPASSRLS", role, read)
		}
		read.Name = requestRole
		if err := checkRequestRole(read); err == nil || !strings.Contains(strings.ToLower(err.Error()), "owns") {
			t.Errorf("boot over a role that owns a table answered %v, want a refusal that names the relation it owns", err)
		}
	})

	t.Run("a_bare_connection_with_no_setting_reads_every_reader_at_its_default", func(t *testing.T) {
		var reading viewerReading
		if err := reading.scan(bareRequestConnection(t, ctx, request).QueryRow(ctx, viewerReadings)); err != nil {
			t.Fatalf("read the readers on a bare connection of the request pool: %v", err)
		}
		if want := readingUnder(requestRole, model.Viewer{}); !reading.equal(want) {
			t.Errorf("a bare connection of the request pool, with no setting, reads %+v, want %+v: dispatch_app and every reader at its fail-closed default", reading, want)
		}
	})

	t.Run("a_reused_connection_reads_every_reader_at_its_default", func(t *testing.T) {
		conn := bareRequestConnection(t, ctx, request)
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sql, args := ViewerSettingsSQL(seesPublic)
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("send the viewer's settings statement: %v", err)
		}
		var inside viewerReading
		if err := inside.scan(tx.QueryRow(ctx, viewerReadings)); err != nil {
			t.Fatalf("read the readers inside the viewer's transaction: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if want := readingUnder(requestRole, seesPublic); !inside.equal(want) {
			t.Errorf("under ViewerSettingsSQL's statement the readers read %+v, want %+v", inside, want)
		}
		var after viewerReading
		if err := after.scan(conn.QueryRow(ctx, viewerReadings)); err != nil {
			t.Fatalf("read the readers once the viewer's transaction ended: %v", err)
		}
		if want := readingUnder(requestRole, model.Viewer{}); !after.equal(want) {
			t.Errorf("the connection, reused after a viewer's transaction, reads %+v with no setting of its own, want %+v", after, want)
		}
	})

	t.Run("the_pool_refuses_a_statement_with_no_viewer_before_any_sql", func(t *testing.T) {
		before := request.Stat().AcquireCount()
		_, err := request.Query(ctx, `select 1`)
		refusals := map[string]error{"Query": err}
		refusals["QueryRow"] = request.QueryRow(ctx, `select 1`).Scan(new(int))
		_, refusals["Exec"] = request.Exec(ctx, `select 1`)
		batch := &pgx.Batch{}
		batch.Queue(`select 1`)
		refusals["SendBatch"] = request.SendBatch(ctx, batch).Close()
		_, refusals["Begin"] = request.Begin(ctx)
		_, refusals["BeginTx"] = request.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		for method, err := range refusals {
			if !errors.Is(err, ErrNoViewer) {
				t.Errorf("%s with no viewer answered %v, want ErrNoViewer", method, err)
			}
		}
		if after := request.Stat().AcquireCount(); after != before {
			t.Errorf("the refusals took %d connections, want none: a statement with no viewer is refused before any SQL", after-before)
		}
	})

	// A RESET ROLE on a request connection returns to the session's default, which is the role
	// its startup message set, so a statement that resets the role still runs as dispatch_app, and
	// so does the next viewer transaction on that connection.
	t.Run("a_reset_role_returns_to_the_request_role", func(t *testing.T) {
		viewed := WithViewer(ctx, seesPublic)
		tx, err := request.Begin(viewed)
		if err != nil {
			t.Fatal(err)
		}
		var pid uint32
		var reset string
		if err := tx.QueryRow(viewed, `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(viewed, `reset role`); err != nil {
			t.Fatalf("reset role on the request pool's connection: %v", err)
		}
		if err := tx.QueryRow(viewed, `select current_user::text`).Scan(&reset); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(viewed); err != nil {
			t.Fatal(err)
		}
		if reset != requestRole {
			t.Fatalf("after reset role the transaction runs as %s, want %s: the connection's role is not its startup default", reset, requestRole)
		}
		for range 2 * int(request.Config().MaxConns) {
			var backend uint32
			var user string
			if err := request.QueryRow(viewed, `select pg_backend_pid(), current_user::text`).Scan(&backend, &user); err != nil {
				t.Fatalf("read under the viewer after the reset: %v", err)
			}
			if backend != pid {
				continue
			}
			if user != requestRole {
				t.Errorf("the next viewer transaction on the connection whose role was reset runs as %s, want %s", user, requestRole)
			}
			return
		}
		t.Fatalf("no viewer statement ran on backend %d, the connection whose role was reset", pid)
	})

	// Under a viewer, each way the request pool runs a statement runs it as dispatch_app with the
	// viewer's six settings, which each reader reads back: a statement in a pipeline, one whose
	// arguments name a mode, which goes in a transaction begun with the settings written into its
	// begin, and a transaction Begin or BeginTx opens, which carries them the same way. The second
	// viewer's person holds a quote and a backslash, which the written-in settings carry as they are.
	t.Run("under_a_viewer_every_statement_runs_as_dispatch_app_with_the_viewers_settings", func(t *testing.T) {
		quoted := model.Viewer{Person: `o'brien\x@example.com`, Session: `ses_'\`, Sees: []string{"PUB"}, AnyPrivate: true, Hidden: []string{"PRIV", "SECRET"}}
		var err error
		for _, viewer := range []model.Viewer{seesPublic, seesBoth, quoted} {
			viewed := WithViewer(ctx, viewer)
			want := readingUnder(requestRole, viewer)
			got := map[string]viewerReading{}
			fail := func(method string, err error) {
				t.Helper()
				t.Errorf("%s under viewer %q: %v", method, viewer.Person, err)
			}
			var reading viewerReading
			if reading, err = readingOfRows(request.Query(viewed, viewerReadings)); err != nil {
				fail("Query", err)
			}
			got["Query"] = reading
			reading = viewerReading{}
			if err := reading.scan(request.QueryRow(viewed, viewerReadings)); err != nil {
				fail("QueryRow", err)
			}
			got["QueryRow"] = reading
			reading = viewerReading{}
			if err := reading.scan(request.QueryRow(viewed, viewerReadings, pgx.QueryExecModeSimpleProtocol)); err != nil {
				fail("QueryRow with a mode", err)
			}
			got["QueryRow with a mode"] = reading
			if reading, err = readingOfRows(request.Query(viewed, viewerReadings, pgx.QueryExecModeExec)); err != nil {
				fail("Query with a mode", err)
			}
			got["Query with a mode"] = reading
			batch := &pgx.Batch{}
			batch.Queue(viewerReadings)
			results := request.SendBatch(viewed, batch)
			reading = viewerReading{}
			if err := reading.scan(results.QueryRow()); err != nil {
				fail("SendBatch", err)
			}
			if err := results.Close(); err != nil {
				fail("SendBatch's close", err)
			}
			got["SendBatch"] = reading
			for method, options := range map[string]*pgx.TxOptions{"Begin": nil, "BeginTx read-only": {AccessMode: pgx.ReadOnly}} {
				var tx pgx.Tx
				if options == nil {
					tx, err = request.Begin(viewed)
				} else {
					tx, err = request.BeginTx(viewed, *options)
				}
				if err != nil {
					fail(method, err)
					continue
				}
				reading = viewerReading{}
				if err := reading.scan(tx.QueryRow(viewed, viewerReadings)); err != nil {
					fail(method, err)
				}
				if err := tx.Commit(viewed); err != nil {
					fail(method+"'s commit", err)
				}
				got[method] = reading
			}
			for method, reading := range got {
				if !reading.equal(want) {
					t.Errorf("%s under viewer %q reads %+v, want %+v", method, viewer.Person, reading, want)
				}
			}
			for name, args := range map[string][]any{"Exec": want.args(), "Exec with a mode": append([]any{pgx.QueryExecModeExec}, want.args()...)} {
				tag, err := request.Exec(viewed, viewerReadingsMatch, args...)
				if err != nil {
					fail(name, err)
				} else if tag.RowsAffected() != 1 {
					t.Errorf("%s under viewer %q matched %d rows of the readings %+v, want 1", name, viewer.Person, tag.RowsAffected(), want)
				}
			}
		}
	})

	t.Run("a_write_commits_and_an_error_rolls_back", func(t *testing.T) {
		viewed := WithViewer(ctx, seesBoth)
		const insertIssue = `insert into issues (key, project_key, number, title, created_by, rank) values ($1, 'PUB', $2, 'A write of the request pool', '{"kind":"user","id":"bob@example.com"}', 'm')`
		stored := func(key string) bool {
			t.Helper()
			var count int
			if err := system.Pool.QueryRow(ctx, `select count(*) from issues where key = $1`, key).Scan(&count); err != nil {
				t.Fatal(err)
			}
			return count == 1
		}
		tx, err := request.Begin(viewed)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(viewed, insertIssue, "PUB-2", 2); err != nil {
			t.Fatalf("write in a transaction: %v", err)
		}
		if err := tx.Commit(viewed); err != nil {
			t.Fatalf("commit: %v", err)
		}
		if !stored("PUB-2") {
			t.Error("a committed transaction's write is not stored")
		}
		if _, err := request.Exec(viewed, insertIssue, "PUB-3", 3); err != nil {
			t.Fatalf("Exec of a write: %v", err)
		}
		if !stored("PUB-3") {
			t.Error("Exec's write is not stored: its own transaction must commit")
		}
		tx, err = request.Begin(viewed)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(viewed, insertIssue, "PUB-4", 4); err != nil {
			t.Fatalf("write in a transaction: %v", err)
		}
		if _, err := tx.Exec(viewed, `select 1 / 0`); err == nil {
			t.Fatal("a division by zero did not fail")
		}
		_ = tx.Rollback(viewed)
		if stored("PUB-4") {
			t.Error("the write of a transaction that failed is stored")
		}
		batch := &pgx.Batch{}
		batch.Queue(insertIssue, "PUB-5", 5)
		batch.Queue(`select 1 / 0`)
		if err := request.SendBatch(viewed, batch).Close(); err == nil {
			t.Error("a batch whose second statement divides by zero did not fail")
		}
		if stored("PUB-5") {
			t.Error("the first write of a batch that failed is stored: the batch's own transaction must roll back")
		}
	})

	// One statement under a viewer is one round trip: its begin, the viewer's settings and its
	// commit go with it as one pipeline. A statement that fails answers its error, and the pool
	// rolls back the transaction it left failed on the same connection before it gives the
	// connection back, so the connection is idle, and the next statement runs on it. The pools hold
	// one connection each, so the next statement takes the same one.
	t.Run("a_statement_under_a_viewer_is_one_round_trip_and_an_error_leaves_no_open_transaction", func(t *testing.T) {
		trips, _, traced := tracedPools(t, ctx, system)
		viewed := WithViewer(ctx, seesPublic)
		const counted = `select count(*) from issues where key = 'PUB-1'`
		// The connection's first pipeline also prepares the statements it has not seen, in a round
		// trip before it; the one counted is sent on a connection that has seen them.
		var backend uint32
		if err := traced.QueryRow(viewed, `select pg_backend_pid()`).Scan(&backend); err != nil {
			t.Fatalf("read the request pool's backend under a viewer: %v", err)
		}
		if _, err := traced.Exec(viewed, counted); err != nil {
			t.Fatalf("Exec under a viewer: %v", err)
		}
		trips.take()
		if _, err := traced.Exec(viewed, counted); err != nil {
			t.Fatalf("Exec under a viewer: %v", err)
		}
		pipeline := "batch: begin; " + requestSettingsSQL + "; " + counted + "; commit"
		if sent := trips.take(); !slices.Equal(sent, []string{pipeline}) {
			t.Errorf("one Exec under a viewer sent %q, want the one batch %q", sent, pipeline)
		}

		const failing = `select count(*) / 0 from issues`
		_, err := traced.Exec(viewed, failing)
		var failed *pgconn.PgError
		if !errors.As(err, &failed) || failed.Code != "22012" {
			t.Fatalf("Exec of a statement that divides by zero under a viewer answered %v, want its division_by_zero error (22012)", err)
		}
		if sent := trips.take(); len(sent) != 2 || sent[1] != "rollback" {
			t.Errorf("the failed Exec sent %q, want its pipeline and then a rollback", sent)
		}
		var state string
		if err := system.Pool.QueryRow(ctx, `select state from pg_stat_activity where pid = $1`, backend).Scan(&state); err != nil {
			t.Fatalf("read the state of backend %d, the request pool's connection: %v", backend, err)
		}
		if state != "idle" {
			t.Errorf("after a failed statement the request pool's connection is %q, want idle: no connection goes back to the pool inside a transaction", state)
		}
		var next uint32
		if err := traced.QueryRow(viewed, `select pg_backend_pid()`).Scan(&next); err != nil {
			t.Fatalf("read under a viewer after the failed statement: %v", err)
		}
		if next != backend {
			t.Errorf("the statement after the failed one ran on backend %d, want %d: the pool closed the connection rather than roll it back", next, backend)
		}
	})

	t.Run("acquire_copy_and_side_pools_are_refused_on_the_request_pool", func(t *testing.T) {
		viewed := WithViewer(ctx, seesBoth)
		refusals := map[string]error{}
		_, refusals["Acquire"] = request.Acquire(viewed)
		refusals["AcquireFunc"] = request.AcquireFunc(viewed, func(*pgxpool.Conn) error { return nil })
		_, refusals["CopyFrom"] = request.CopyFrom(viewed, pgx.Identifier{"issues"}, []string{"key"}, pgx.CopyFromRows(nil))
		_, refusals["Listener"] = request.Listener(viewed)
		_, refusals["Dedicated"] = request.Dedicated(viewed, "dispatch-request-pool-row")
		_, refusals["Rooms"] = request.Rooms()
		_, refusals["RoomAppends"] = request.RoomAppends()
		_, refusals["Compaction"] = request.Compaction()
		_, refusals["Horizon"] = request.Horizon()
		_, refusals["Outbox"] = request.Outbox()
		_, refusals["TextTrees"] = request.TextTrees()
		_, refusals["Leases"] = request.Leases()
		_, refusals["Healthy"] = request.Healthy(viewed)
		for method, err := range refusals {
			if !errors.Is(err, ErrRequestPoolRefuses) {
				t.Errorf("%s on the request pool answered %v, want ErrRequestPoolRefuses", method, err)
			}
		}
		if idle := request.AcquireAllIdle(viewed); len(idle) != 0 {
			for _, conn := range idle {
				conn.Release()
			}
			t.Errorf("AcquireAllIdle on the request pool handed out %d connections, want none", len(idle))
		}
	})

	t.Run("a_read_at_a_cut_runs_as_dispatch_app_under_the_viewer", func(t *testing.T) {
		atCut := asof.WithCut(WithViewer(ctx, seesPublic), asof.CutAt(time.Now()))
		want := readingUnder(requestRole, seesPublic)
		got := map[string]viewerReading{}
		var reading viewerReading
		if err := reading.scan(request.QueryRow(atCut, viewerReadings)); err != nil {
			t.Fatalf("QueryRow at a cut: %v", err)
		}
		got["QueryRow"] = reading
		reading, err := readingOfRows(request.Query(atCut, viewerReadings))
		if err != nil {
			t.Fatalf("Query at a cut: %v", err)
		}
		got["Query"] = reading
		batch := &pgx.Batch{}
		batch.Queue(viewerReadings)
		results := request.SendBatch(atCut, batch)
		reading = viewerReading{}
		if err := reading.scan(results.QueryRow()); err != nil {
			t.Fatalf("SendBatch at a cut: %v", err)
		}
		if err := results.Close(); err != nil {
			t.Fatalf("SendBatch's close at a cut: %v", err)
		}
		got["SendBatch"] = reading
		tx, err := request.Begin(atCut)
		if err != nil {
			t.Fatalf("Begin at a cut: %v", err)
		}
		reading = viewerReading{}
		if err := reading.scan(tx.QueryRow(atCut, viewerReadings)); err != nil {
			t.Fatalf("a read in a transaction opened at a cut: %v", err)
		}
		_ = tx.Rollback(atCut)
		got["Begin"] = reading
		for method, reading := range got {
			if !reading.equal(want) {
				t.Errorf("%s at a cut under a viewer reads %+v, want %+v", method, reading, want)
			}
		}
		reading = viewerReading{}
		if err := reading.scan(system.Pool.QueryRow(atCut, viewerReadings)); err != nil {
			t.Fatalf("QueryRow at a cut on the system pool: %v", err)
		}
		if !reading.equal(owner) {
			t.Errorf("the system pool at a cut, under a context with a viewer, reads %+v, want the owner's %+v: it sends no settings", reading, owner)
		}
	})

	t.Run("the_system_work_mark_runs_on_the_system_pool", func(t *testing.T) {
		marked := WithSystemWork(ctx)
		var reading viewerReading
		if err := reading.scan(request.QueryRow(marked, viewerReadings)); err != nil {
			t.Fatalf("read under the system-work mark: %v", err)
		}
		if !reading.equal(owner) {
			t.Errorf("under the system-work mark the request pool reads %+v, want the owner's %+v", reading, owner)
		}
		tx, err := request.Begin(marked)
		if err != nil {
			t.Fatalf("Begin under the system-work mark: %v", err)
		}
		defer tx.Rollback(marked)
		var user string
		if err := tx.QueryRow(marked, `select current_user::text`).Scan(&user); err != nil || user != login {
			t.Errorf("a transaction under the system-work mark runs as %s (%v), want the owner %s", user, err, login)
		}
	})

	t.Run("a_viewer_wins_over_the_system_work_mark", func(t *testing.T) {
		want := readingUnder(requestRole, seesPublic)
		for name, both := range map[string]context.Context{
			"the viewer over the mark": WithViewer(WithSystemWork(ctx), seesPublic),
			"the mark over the viewer": WithSystemWork(WithViewer(ctx, seesPublic)),
		} {
			var reading viewerReading
			if err := reading.scan(request.QueryRow(both, viewerReadings)); err != nil {
				t.Fatalf("%s: read: %v", name, err)
			}
			if !reading.equal(want) {
				t.Errorf("%s: the request pool reads %+v, want %+v", name, reading, want)
			}
		}
	})

	t.Run("neither_viewer_nor_mark_is_refused", func(t *testing.T) {
		if err := request.QueryRow(ctx, `select 1`).Scan(new(int)); !errors.Is(err, ErrNoViewer) {
			t.Errorf("QueryRow with neither a viewer nor the mark answered %v, want ErrNoViewer", err)
		}
		if _, err := request.Begin(ctx); !errors.Is(err, ErrNoViewer) {
			t.Errorf("Begin with neither a viewer nor the mark answered %v, want ErrNoViewer", err)
		}
	})

	t.Run("a_cleared_mark_is_refused_with_no_viewer", func(t *testing.T) {
		cleared := WithoutSystemWork(WithSystemWork(ctx))
		if err := request.QueryRow(cleared, `select 1`).Scan(new(int)); !errors.Is(err, ErrNoViewer) {
			t.Errorf("QueryRow on a context marked as system work and then cleared, with no viewer, answered %v, want ErrNoViewer", err)
		}
		if _, err := request.Begin(cleared); !errors.Is(err, ErrNoViewer) {
			t.Errorf("Begin on a context marked as system work and then cleared, with no viewer, answered %v, want ErrNoViewer", err)
		}
	})

	// BeginViewed runs its transaction as dispatch_app under the viewer it is given, on the system
	// pool and on a request pool, whatever viewer or mark the context carries; and the transaction
	// carries its settings for AsOwner, which switches nothing on one whose viewer reads every row.
	t.Run("begin_viewed_runs_as_dispatch_app_under_the_viewer_it_is_given", func(t *testing.T) {
		want := readingUnder(requestRole, seesPublic)
		for _, pool := range []struct {
			name string
			pool *Pool
		}{{"the system pool", system.Pool}, {"the request pool", request}} {
			for under, carried := range map[string]context.Context{
				"no viewer and no mark": ctx, "another viewer": WithViewer(ctx, seesBoth), "the system-work mark": WithSystemWork(ctx),
			} {
				tx, err := BeginViewed(carried, pool.pool, seesPublic, pgx.TxOptions{})
				if err != nil {
					t.Errorf("BeginViewed on %s under %s: %v", pool.name, under, err)
					continue
				}
				var reading viewerReading
				if err := reading.scan(tx.QueryRow(carried, viewerReadings)); err != nil {
					t.Errorf("a read in BeginViewed's transaction on %s under %s: %v", pool.name, under, err)
				}
				_ = tx.Rollback(carried)
				if !reading.equal(want) {
					t.Errorf("BeginViewed's transaction on %s under %s reads %+v, want %+v", pool.name, under, reading, want)
				}
			}
		}
		everyRow := model.Viewer{Person: "carol@example.com", Open: true, Sees: []string{"PUB"}, EveryProject: true}
		tx, err := BeginViewed(ctx, system.Pool, everyRow, pgx.TxOptions{})
		if err != nil {
			t.Fatalf("BeginViewed under a viewer that reads every row: %v", err)
		}
		defer tx.Rollback(ctx)
		var inside string
		if err := AsOwner(ctx, tx, ownerRuleOfTheRows, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select current_user::text`).Scan(&inside)
		}); err != nil {
			t.Fatalf("AsOwner on BeginViewed's transaction: %v", err)
		}
		if inside != requestRole {
			t.Errorf("AsOwner on BeginViewed's transaction under a viewer that reads every row ran its rule as %s, want %s: it reads the transaction's settings and switches nothing", inside, requestRole)
		}
	})

	t.Run("begin_viewed_and_the_pool_refuse_a_viewer_its_settings_cannot_carry_before_any_sql", func(t *testing.T) {
		systemBefore, requestBefore := system.Pool.Stat().AcquireCount(), request.Stat().AcquireCount()
		for name, viewer := range map[string]model.Viewer{
			"a key of Sees holding a comma":   {Person: "dave@example.com", Sees: []string{"PUB,PRIV"}},
			"a key of Hidden holding a comma": {Person: "dave@example.com", Sees: []string{"PUB"}, Hidden: []string{"PRIV,OTHER"}},
			"a person holding a NUL byte":     {Person: "dave\x00@example.com", Sees: []string{"PUB"}},
		} {
			if tx, err := BeginViewed(ctx, system.Pool, viewer, pgx.TxOptions{}); err == nil {
				_ = tx.Rollback(ctx)
				t.Errorf("BeginViewed of %s opened a transaction, want a refusal", name)
			}
			if err := request.QueryRow(WithViewer(ctx, viewer), `select 1`).Scan(new(int)); err == nil {
				t.Errorf("the request pool ran a statement under %s, want a refusal", name)
			}
		}
		if after := system.Pool.Stat().AcquireCount(); after != systemBefore {
			t.Errorf("BeginViewed's refusals took %d connections of the system pool, want none", after-systemBefore)
		}
		if after := request.Stat().AcquireCount(); after != requestBefore {
			t.Errorf("the request pool's refusals took %d of its connections, want none", after-requestBefore)
		}
	})

	t.Run("as_owner_switches_back_even_when_its_rule_fails", func(t *testing.T) {
		viewed := WithViewer(ctx, seesPublic)
		tx, err := request.Begin(viewed)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(viewed)
		runsAs := func(when, want string) {
			t.Helper()
			var user string
			if err := tx.QueryRow(viewed, `select current_user::text`).Scan(&user); err != nil {
				t.Fatalf("%s: read: %v", when, err)
			}
			if user != want {
				t.Errorf("%s the transaction runs as %s, want %s", when, user, want)
			}
		}
		runsAs("before AsOwner", requestRole)
		if err := AsOwner(viewed, tx, ownerRuleOfTheRows, func(pgx.Tx) error {
			runsAs("inside AsOwner", login)
			return nil
		}); err != nil {
			t.Fatalf("AsOwner: %v", err)
		}
		runsAs("after AsOwner", requestRole)
		refused := errors.New("the rule refuses the write")
		if err := AsOwner(viewed, tx, ownerRuleOfTheRows, func(pgx.Tx) error {
			runsAs("inside AsOwner over a rule that fails", login)
			return refused
		}); !errors.Is(err, refused) {
			t.Errorf("AsOwner over a rule that fails answered %v, want the rule's error", err)
		}
		runsAs("after AsOwner over a rule that failed", requestRole)
	})

	// A context that ends inside the rule ends before AsOwner's switch back is sent: pgx answers
	// that statement on the client and sends nothing, so the transaction is still open, as the
	// owner. AsOwner rolls it back, so the caller's next statement on it, sent under a context that
	// has not ended, is refused (pgx.ErrTxClosed) rather than run as the owner.
	t.Run("as_owner_rolls_back_a_transaction_whose_context_ended_before_the_switch_back", func(t *testing.T) {
		live := WithViewer(ctx, seesPublic)
		ending, cancel := context.WithCancel(live)
		defer cancel()
		tx, err := request.Begin(ending)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(live)
		var inside string
		err = AsOwner(ending, tx, ownerRuleOfTheRows, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ending, `select current_user::text`).Scan(&inside); err != nil {
				return err
			}
			cancel()
			return nil
		})
		if inside != login {
			t.Fatalf("inside AsOwner the rule ran as %q, want the owner %s: the case needs a transaction AsOwner switches", inside, login)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("AsOwner whose context ended inside the rule answered %v, want the switch back's failure, context.Canceled", err)
		}
		var after string
		if err := tx.QueryRow(live, `select current_user::text`).Scan(&after); !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("after AsOwner failed to put %s back, the next statement on its transaction ran as %q (%v), want it refused with pgx.ErrTxClosed: the transaction rolled back, not left open as the owner", requestRole, after, err)
		}
	})

	// AsOwner decides whether to switch the role by the settings its transaction began with: a
	// viewer that reads every row (model.Viewer.ReadsEveryRow) is passed every row, so the owner
	// would read the same and AsOwner sends only the rule's statements; any other viewer of the
	// request role is switched to the owner and back, three statements in all for a rule of one.
	t.Run("as_owner_switches_to_the_owner_only_where_the_viewer_does_not_read_every_row", func(t *testing.T) {
		trips, _, traced := tracedPools(t, ctx, system)
		for _, state := range []struct {
			name     string
			viewer   model.Viewer
			switches bool
		}{
			{"an open viewer while no project is private", model.Viewer{Person: "carol@example.com", Open: true, Sees: []string{"PUB"}, EveryProject: true}, false},
			{"the server's own viewer", *model.ServerViewer, false},
			{"an open viewer while a project is private", seesPublic, true},
			{"a limited viewer", model.Viewer{Person: "dave@example.com", Sees: []string{"PUB"}}, true},
		} {
			t.Run(strings.ReplaceAll(state.name, " ", "_"), func(t *testing.T) {
				viewed := WithViewer(ctx, state.viewer)
				tx, err := traced.Begin(viewed)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(viewed)
				trips.take()
				var inside string
				if err := AsOwner(viewed, tx, ownerRuleOfTheRows, func(tx pgx.Tx) error {
					return tx.QueryRow(viewed, `select current_user::text`).Scan(&inside)
				}); err != nil {
					t.Fatalf("AsOwner: %v", err)
				}
				sent := trips.take()
				var after string
				if err := tx.QueryRow(viewed, `select current_user::text`).Scan(&after); err != nil {
					t.Fatal(err)
				}
				if state.switches && (inside != login || len(sent) != 3) {
					t.Errorf("inside AsOwner the rule ran as %q over %d statements (%q), want the owner %q over 3 (the switch, the rule's read, the switch back)", inside, len(sent), sent, login)
				}
				if !state.switches && (inside != requestRole || len(sent) != 1) {
					t.Errorf("AsOwner under a viewer that reads every row ran its rule as %q over %d statements (%q), want %s over the rule's one", inside, len(sent), sent, requestRole)
				}
				if after != requestRole {
					t.Errorf("after AsOwner the transaction runs as %s, want %s", after, requestRole)
				}
			})
		}
	})

	// AsOwnerIn on the request pool runs each of the rule's statements in a transaction of its own
	// whose settings statement sets the role to none, so it runs as the owner where AsOwner would
	// switch, and as dispatch_app where the viewer reads every row; a statement sent through what
	// the rule was handed once AsOwnerIn returned is refused.
	t.Run("as_owner_in_on_the_request_pool_runs_each_statement_as_the_owner", func(t *testing.T) {
		everyRow := model.Viewer{Person: "carol@example.com", Open: true, Sees: []string{"PUB"}, EveryProject: true}
		for _, state := range []struct {
			name   string
			viewer model.Viewer
			want   string
		}{{"a viewer that does not read every row", seesPublic, login}, {"a viewer that reads every row", everyRow, requestRole}} {
			viewed := WithViewer(ctx, state.viewer)
			var handed Queryer
			var byRow, byRows string
			if err := AsOwnerIn(viewed, request, ownerRuleOfTheRows, func(q Queryer) error {
				handed = q
				if err := q.QueryRow(viewed, `select current_user::text`).Scan(&byRow); err != nil {
					return err
				}
				rows, err := q.Query(viewed, `select current_user::text`)
				if err != nil {
					return err
				}
				users, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if len(users) == 1 {
					byRows = users[0]
				}
				return err
			}); err != nil {
				t.Fatalf("%s: AsOwnerIn on the request pool: %v", state.name, err)
			}
			if byRow != state.want || byRows != state.want {
				t.Errorf("%s: AsOwnerIn's rule ran QueryRow as %q and Query as %q, want %s", state.name, byRow, byRows, state.want)
			}
			if err := handed.QueryRow(viewed, `select 1`).Scan(new(int)); !errors.Is(err, errOwnerReadEnded) {
				t.Errorf("%s: a statement through the pool AsOwnerIn handed its rule, sent once AsOwnerIn returned, answered %v, want errOwnerReadEnded", state.name, err)
			}
		}
	})

	t.Run("as_owner_on_a_system_transaction_leaves_the_owner_role", func(t *testing.T) {
		tx, err := system.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		var inside, after string
		if err := AsOwner(ctx, tx, ownerRuleOfTheRows, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select current_user::text`).Scan(&inside)
		}); err != nil {
			t.Fatalf("AsOwner on a system-pool transaction: %v", err)
		}
		if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if inside != login || after != login {
			t.Errorf("AsOwner on a system-pool transaction ran as %s and left %s, want the owner %s both times", inside, after, login)
		}
	})

	t.Run("require_viewer_refuses_a_context_with_no_viewer", func(t *testing.T) {
		if err := RequireViewer(ctx); !errors.Is(err, ErrNoViewer) {
			t.Fatalf("RequireViewer of a context with neither a viewer nor the mark answered %v, want ErrNoViewer", err)
		}
		if err := RequireViewer(WithSystemWork(ctx)); !errors.Is(err, ErrNoViewer) {
			t.Errorf("RequireViewer of a context marked as system work with no viewer answered %v, want ErrNoViewer", err)
		}
		if err := RequireViewer(WithViewer(WithSystemWork(ctx), seesPublic)); err != nil {
			t.Errorf("RequireViewer of a marked context with a viewer answered %v, want nil", err)
		}
		viewer, ok := ViewerFrom(WithViewer(ctx, seesPublic))
		carried, isModel := viewer.(model.Viewer)
		if !ok || !isModel || carried.Person != seesPublic.Person || !slices.Equal(carried.Sees, seesPublic.Sees) {
			t.Errorf("ViewerFrom gives %#v, %t, want the model.Viewer the context carries", viewer, ok)
		}
		if viewer, ok := ViewerFrom(ctx); ok || viewer != nil {
			t.Errorf("ViewerFrom of a context with no viewer gives %#v, %t, want nil and false", viewer, ok)
		}
	})
}

// tracedRoundTrips records each round trip a pool it traces sends: a statement sent on its own by
// its SQL, and a batch as "batch: " and its statements' SQL, separated by "; ".
type tracedRoundTrips struct {
	mu    sync.Mutex
	trips []string
}

func (r *tracedRoundTrips) add(trip string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trips = append(r.trips, trip)
}

// take answers the round trips recorded since the last take.
func (r *tracedRoundTrips) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.trips
	r.trips = nil
	return taken
}

func (r *tracedRoundTrips) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.add(data.SQL)
	return ctx
}

func (r *tracedRoundTrips) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *tracedRoundTrips) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := make([]string, len(data.Batch.QueuedQueries))
	for index, queued := range data.Batch.QueuedQueries {
		statements[index] = queued.SQL
	}
	r.add("batch: " + strings.Join(statements, "; "))
	return ctx
}

func (r *tracedRoundTrips) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *tracedRoundTrips) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
