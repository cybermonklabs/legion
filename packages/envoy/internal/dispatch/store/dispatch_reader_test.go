package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// dispatchReaderColumnsVersion is the migration that grants the read role dispatch_reader the
// columns it reads, each by name (20261216054103_dispatch_reader_columns.up.sql).
const dispatchReaderColumnsVersion = 20261216054103

// dispatchReaderWithheld is each column that existed at dispatchReaderColumnsVersion and that the
// migration does not grant, as <table>.<column>: the credential columns, and the state of a GitHub
// link that has not completed.
var dispatchReaderWithheld = []string{
	"agent_read_tokens.token_hash",
	"agent_tokens.token_hash",
	"github_connections.access_token",
	"github_connections.refresh_token",
	"github_pending_links.nonce",
	"people.refresh_token",
}

// dispatchReaderNeverRead is each column that dispatch_reader may never read on the newest schema,
// the store's one list of them: the columns of dispatchReaderWithheld, and each credential column
// that a later migration adds, which that migration names here and grants to no one
// (TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema). A column named here before a migration
// makes it is not read until then.
var dispatchReaderNeverRead = slices.Concat(dispatchReaderWithheld, []string{
	// The hash of a passkey link's token, the credential column of a table no migration has made
	// yet; the production read login's grants withheld it ahead of that table.
	"passkey_links.token_sha256",
})

// readerProbe is one transaction, rolled back when the test ends, that holds a role of its own
// with the membership of dispatch_reader that a read login has (INHERIT TRUE). CREATE ROLE is
// transactional, and a role is the server's, not the database's, so nothing the probe makes
// outlives the test. The test login takes SET on the role it makes, as ownerlock_fleet_gate_test.go
// does: on PostgreSQL 16 and later a CREATEROLE login that is no superuser, an issue pod's, gets
// ADMIN on the role it makes and not SET, and `set role` refuses it (SQLSTATE 42501).
type readerProbe struct {
	t      *testing.T
	tx     pgx.Tx
	reader string
}

func newReaderProbe(t *testing.T, st *Store) *readerProbe {
	t.Helper()
	tx, err := st.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(t.Context()) })
	p := &readerProbe{t: t, tx: tx, reader: pgx.Identifier{"dispatch_reader_probe_" + uuid.NewString()}.Sanitize()}
	p.exec("create role " + p.reader + " nologin inherit")
	p.exec("grant " + p.reader + " to current_user with set true, inherit false")
	p.exec("grant dispatch_reader to " + p.reader + " with inherit true, set false")
	return p
}

func (p *readerProbe) exec(statement string) {
	p.t.Helper()
	if _, err := p.tx.Exec(p.t.Context(), statement); err != nil {
		p.t.Fatalf("%s: %v", statement, err)
	}
}

// as runs query as role in a savepoint it rolls back, and answers the query's error. SET LOCAL
// ROLE goes with the savepoint.
func (p *readerProbe) as(role, query string) error {
	p.t.Helper()
	sp, err := p.tx.Begin(p.t.Context())
	if err != nil {
		p.t.Fatal(err)
	}
	defer sp.Rollback(p.t.Context())
	if _, err := sp.Exec(p.t.Context(), "set local role "+role); err != nil {
		p.t.Fatalf("set local role %s: %v", role, err)
	}
	rows, err := sp.Query(p.t.Context(), query)
	if err != nil {
		return err
	}
	for rows.Next() {
	}
	rows.Close()
	return rows.Err()
}

// strings answers the one text column of each row of query, run as the probe's own session.
func (p *readerProbe) strings(query string) []string {
	p.t.Helper()
	rows, err := p.tx.Query(p.t.Context(), query)
	if err != nil {
		p.t.Fatalf("%s: %v", query, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		p.t.Fatalf("%s: %v", query, err)
	}
	return out
}

func isPermissionDenied(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501"
}

// TestTheReadRoleReadsNoColumnAMigrationDidNotGrant: a column a migration adds to a table the role
// reads, and a table a migration makes, are refused to a member of dispatch_reader with SQLSTATE
// 42501 until a migration grants them. The planted names look like what they would hold. One
// column goes on projects, a table no column of which was withheld before, and one on people,
// which has a withheld column.
//
// Control, in the test: a role granted as the read login was granted before
// dispatch_reader_columns, SELECT on every table and the owner's default privilege on later
// tables, reads each planted column. So the refusal is the role's grants, and the probe can see a
// column that is readable.
func TestTheReadRoleReadsNoColumnAMigrationDidNotGrant(t *testing.T) {
	t.Parallel()
	p := newReaderProbe(t, OpenLatestMigratedTestStore(t))
	control := pgx.Identifier{"dispatch_reader_control_" + uuid.NewString()}.Sanitize()
	p.exec("create role " + control + " nologin")
	p.exec("grant " + control + " to current_user with set true, inherit false")
	p.exec("grant select on all tables in schema public to " + control)
	p.exec("alter default privileges in schema public grant select on tables to " + control)

	p.exec("alter table projects add column webhook_secret text")
	p.exec("alter table people add column api_secret_token text")
	p.exec("create table planted_credentials (id bigint primary key, client_secret text)")
	for _, query := range []string{
		"select webhook_secret from projects",
		"select * from projects",
		"select api_secret_token from people",
		"select * from people",
		"select client_secret from planted_credentials",
		"select count(*) from planted_credentials",
	} {
		if err := p.as(p.reader, query); !isPermissionDenied(err) {
			t.Errorf("%s as a member of dispatch_reader: %v, want permission denied (42501)", query, err)
		}
		if err := p.as(control, query); err != nil {
			t.Errorf("control: %s as a role with the former grants: %v, want it read", query, err)
		}
	}
}

// readerGrantFaults is each privilege of dispatch_reader through which a later column or a later
// table would be readable with no migration that names it, and each write: a table-level privilege
// on a relation, a column write, a privilege on a sequence, a default privilege that names the
// role, and a membership of the role in another role, whose privileges each member would reach. It
// reads the catalog of the database, so it sees what any migration granted, in any schema, but on
// the members of an extension, which keep the grants their extension gives.
const readerGrantFaults = `
with relations as (
  select c.oid, c.relkind
    from pg_class c join pg_namespace n on n.oid = c.relnamespace
   where n.nspname !~ '^pg_' and n.nspname <> 'information_schema'
     and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
)
select format('table privilege on %s', r.oid::regclass)
  from relations r
 where r.relkind in ('r', 'p', 'v', 'm', 'f')
   and has_table_privilege('dispatch_reader', r.oid, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER, MAINTAIN')
union all
select format('column write on %s.%I', r.oid::regclass, a.attname)
  from relations r join pg_attribute a on a.attrelid = r.oid and a.attnum > 0 and not a.attisdropped
 where r.relkind in ('r', 'p', 'v', 'm', 'f')
   and has_column_privilege('dispatch_reader', r.oid, a.attnum, 'INSERT, UPDATE, REFERENCES')
union all
select format('sequence privilege on %s', r.oid::regclass)
  from relations r
 where case when r.relkind = 'S' then has_sequence_privilege('dispatch_reader', r.oid, 'USAGE, SELECT, UPDATE') else false end
union all
select format('default privilege of %s on objects of type %s', pg_get_userbyid(d.defaclrole), d.defaclobjtype)
  from pg_default_acl d cross join lateral aclexplode(d.defaclacl) x
 where x.grantee = 'dispatch_reader'::regrole
union all
select format('membership of %s', m.roleid::regrole)
  from pg_auth_members m
 where m.member = 'dispatch_reader'::regrole
order by 1`

// TestTheReadRoleHoldsNoGrantThatReachesALaterColumn: through the newest migration, dispatch_reader
// reads only by column, writes nothing and inherits no other role, so a column or a table a later
// migration adds is unreadable to it until a migration names it. The role cannot log in.
//
// Control, in the test: each kind of fault, made in a transaction the test rolls back, is found.
func TestTheReadRoleHoldsNoGrantThatReachesALaterColumn(t *testing.T) {
	t.Parallel()
	p := newReaderProbe(t, OpenLatestMigratedTestStore(t))
	if faults := p.strings(readerGrantFaults); len(faults) > 0 {
		t.Errorf("dispatch_reader holds privileges that reach later columns or write: %q", faults)
	}
	attributes := p.strings(`select format('login %s, superuser %s, createrole %s, createdb %s, bypassrls %s', rolcanlogin, rolsuper, rolcreaterole, rolcreatedb, rolbypassrls) from pg_roles where rolname = 'dispatch_reader'`)
	if want := []string{"login f, superuser f, createrole f, createdb f, bypassrls f"}; !slices.Equal(attributes, want) {
		t.Errorf("dispatch_reader's attributes are %q, want %q", attributes, want)
	}

	control := pgx.Identifier{"dispatch_reader_control_" + uuid.NewString()}.Sanitize()
	p.exec("create role " + control + " nologin")
	p.exec("grant select on table issues to dispatch_reader")
	p.exec("grant update (title) on table issues to dispatch_reader")
	p.exec("grant usage on sequence " + p.strings(`select c.oid::regclass::text from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and c.relkind = 'S' order by 1 limit 1`)[0] + " to dispatch_reader")
	p.exec("alter default privileges in schema public grant select on tables to dispatch_reader")
	p.exec("grant " + control + " to dispatch_reader")
	found := p.strings(readerGrantFaults)
	for _, want := range []string{"table privilege on issues", "column write on issues.title", "sequence privilege on ", "default privilege of ", "membership of "} {
		if !slices.ContainsFunc(found, func(fault string) bool { return strings.HasPrefix(fault, want) }) {
			t.Errorf("control: after a grant that makes the fault %q, the read finds %q", want, found)
		}
	}
}

// TestTheReadRoleMigrationEndsTheFormerGrants: on a database where a deployment already gave
// dispatch_reader SELECT on every table and the migration owner's default privileges on later
// tables and schemas, as production's grant job did, the migration takes each of them away, so a
// table a later migration makes is unreadable to the role. The setup's own fault read finds those
// grants first, which is the control.
func TestTheReadRoleMigrationEndsTheFormerGrants(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openMigratedTestStore(t, migrationBefore(t, dispatchReaderColumnsVersion))
	for _, statement := range []string{
		`do $$ begin
		   if not exists (select from pg_roles where rolname = 'dispatch_reader') then create role dispatch_reader nologin; end if;
		 exception when duplicate_object or unique_violation then null;
		 end $$`,
		"grant select on all tables in schema public to dispatch_reader",
		"alter default privileges grant select on tables to dispatch_reader",
		"alter default privileges grant usage on schemas to dispatch_reader",
	} {
		if _, err := st.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	faults := func() []string {
		rows, err := st.Pool.Query(ctx, readerGrantFaults)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := faults()
	for _, want := range []string{"table privilege on issues", "default privilege of "} {
		if !slices.ContainsFunc(before, func(fault string) bool { return strings.HasPrefix(fault, want) }) {
			t.Fatalf("control: with the former grants in place, the fault read finds %q, want a fault %q", before, want)
		}
	}

	migrateThrough(t, st, dispatchReaderColumnsVersion)
	if after := faults(); len(after) > 0 {
		t.Errorf("after dispatch_reader_columns, dispatch_reader still holds %q", after)
	}
	p := newReaderProbe(t, st)
	p.exec("create table planted_credentials (id bigint primary key, client_secret text)")
	if err := p.as(p.reader, "select client_secret from planted_credentials"); !isPermissionDenied(err) {
		t.Errorf("a table made after the migration reads %v to a member of dispatch_reader, want permission denied (42501)", err)
	}
}

// TestTheReadRoleReadsEveryColumnButTheWithheldAtItsMigration: at dispatch_reader_columns,
// dispatch_reader reads each column of each table and view by name but the columns of
// dispatchReaderWithheld, so each read the read login made before keeps working, and no credential
// column is readable. Each withheld column exists, so the list names no column the migration could
// leave out by accident of its name.
//
// Control, in the test: with SELECT on a withheld column granted in a transaction the test rolls
// back, the read names it. An enumeration that finds no column fails the test.
func TestTheReadRoleReadsEveryColumnButTheWithheldAtItsMigration(t *testing.T) {
	t.Parallel()
	p := newReaderProbe(t, openMigratedTestStore(t, dispatchReaderColumnsVersion))
	const columns = `
		select format('%s.%s', c.relname, a.attname), has_column_privilege('dispatch_reader', c.oid, a.attnum, 'SELECT')
		  from pg_class c join pg_namespace n on n.oid = c.relnamespace
		  join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		 where n.nspname = 'public' and c.relkind in ('r', 'p', 'v', 'm', 'f') and not c.relispartition
		 order by 1`
	mismatches := func() (wrong []string, seen int, withheldSeen []string) {
		rows, err := p.tx.Query(t.Context(), columns)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var column string
			var readable bool
			if err := rows.Scan(&column, &readable); err != nil {
				t.Fatal(err)
			}
			seen++
			withheld := slices.Contains(dispatchReaderWithheld, column)
			if withheld {
				withheldSeen = append(withheldSeen, column)
			}
			if readable == withheld {
				wrong = append(wrong, column)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return wrong, seen, withheldSeen
	}
	wrong, seen, withheldSeen := mismatches()
	if seen == 0 {
		t.Fatal("the read enumerated no column of schema public, so it shows nothing")
	}
	if len(wrong) > 0 {
		t.Errorf("of %d columns, dispatch_reader reads a withheld one or cannot read another: %q. A column that a migration "+
			"numbered below %d adds is granted in that version's grants or withheld in dispatchReaderWithheld; once %d is "+
			"merged, a migration merged later with a lower number is renumbered above it", seen, wrong, dispatchReaderColumnsVersion, dispatchReaderColumnsVersion)
	}
	if !slices.Equal(withheldSeen, dispatchReaderWithheld) {
		t.Errorf("the withheld columns that exist are %q, want each of %q", withheldSeen, dispatchReaderWithheld)
	}

	p.exec("grant select (token_hash) on agent_tokens to dispatch_reader")
	if wrong, _, _ := mismatches(); !slices.Equal(wrong, []string{"agent_tokens.token_hash"}) {
		t.Errorf("control: with token_hash granted, the read finds %q, want agent_tokens.token_hash alone", wrong)
	}
}

// TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema: after every migration, dispatch_reader
// may read no column of dispatchReaderNeverRead (has_column_privilege, so a table-level grant, a
// column grant and a grant to PUBLIC all count). A later migration that grants one by mistake, by
// name or with a list copied from the schema, fails it; the test at dispatchReaderColumnsVersion
// alone would not see that migration. A listed column that a later migration drops is not read.
//
// Control, in the test: with SELECT on agent_tokens.token_hash granted in a transaction the test
// rolls back, as such a migration would grant it, the read names it. A read that finds none of the
// listed columns fails the test, since it then shows nothing.
func TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema(t *testing.T) {
	t.Parallel()
	p := newReaderProbe(t, OpenLatestMigratedTestStore(t))
	readable := func() (found int, read []string) {
		rows, err := p.tx.Query(t.Context(), `
			select format('%s.%s', c.relname, a.attname), has_column_privilege('dispatch_reader', c.oid, a.attnum, 'SELECT')
			  from pg_class c join pg_namespace n on n.oid = c.relnamespace
			  join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
			 where n.nspname = 'public' and format('%s.%s', c.relname, a.attname) = any($1)
			 order by 1`, dispatchReaderNeverRead)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var column string
			var canRead bool
			if err := rows.Scan(&column, &canRead); err != nil {
				t.Fatal(err)
			}
			found++
			if canRead {
				read = append(read, column)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return found, read
	}
	found, read := readable()
	if found == 0 {
		t.Fatalf("the newest schema holds none of %q, so the read shows nothing", dispatchReaderNeverRead)
	}
	if len(read) > 0 {
		t.Errorf("after every migration dispatch_reader may read the withheld columns %q", read)
	}

	p.exec("grant select (token_hash) on agent_tokens to dispatch_reader")
	if _, read := readable(); !slices.Equal(read, []string{"agent_tokens.token_hash"}) {
		t.Errorf("control: with token_hash granted, the read finds %q, want agent_tokens.token_hash alone", read)
	}
}

// TestTheReadRoleRunsTheOperatorsReads: a member of dispatch_reader runs the reads production's
// operators make with the read login: their documented examples, their check of the vacuum
// sessions' tables, and the reads their image build records and their CI fixtures make. Each names
// its columns, as a reader of a table with a withheld column must, but for a SELECT * of
// issues, whose every column is granted. That read fails once a later migration adds a column to
// issues and grants it no SELECT: grant the column in that migration, or withhold it on purpose and
// name it in this read.
func TestTheReadRoleRunsTheOperatorsReads(t *testing.T) {
	t.Parallel()
	p := newReaderProbe(t, OpenLatestMigratedTestStore(t))
	for _, query := range []string{
		"select max(heartbeat_at), now() from public.server_processes",
		"select pg_database_size(current_database())",
		"select max(version) from public.schema_migrations",
		"select type, count(*) from public.events where type in ('comment.created', 'comment.edited', 'comment.deleted') group by type",
		"select key, project_key, status, priority, assignee, claimed_by, updated_at from public.issues where status <> 'done' and priority = 0",
		"select * from public.issues limit 1",
		"select id, owner, name, prefix, scopes, projects, created_at, last_used_at, revoked_at from public.agent_tokens",
		"select id, owner, name, prefix, scopes, created_at, last_used_at, revoked_at from public.agent_read_tokens",
		"select email, name, sub, member_kind, signed_in_at, confirmed_at, signin_epoch from public.people",
		"select issuer, subject, state, github_user_id, github_login, access_expires_at, refresh_expires_at from public.github_connections",
		"select person, issuer, subject, created_at, consumed_at from public.github_pending_links",
		"select ok, error, read_at from public.legion_reads order by read_at desc, id desc limit 1",
		"select from_kind, from_id, kind, to_kind, to_id from public.graph_edges limit 1",
		"select count(*) from public.meaning_vectors",
		"select exists (select from public.embeddings where kind = any(array['issue']) and embedding is not null and model is distinct from 'x')",
		"select repo, number, head_sha, state, merged_at from public.pull_request_heads order by event_at desc limit 5",
		"select issue_key, verdict, created_at from public.check_results order by created_at desc limit 5",
		"select pg_total_relation_size('public.events'), pg_relation_size('public.issues')",
		`select n.nspname, c.relname, c.relkind, c.relpages, c.reltuples, pg_table_size(c.oid), s.n_live_tup, s.last_autovacuum
		   from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		   left join pg_catalog.pg_stat_user_tables s on s.relid = c.oid
		  where n.nspname !~ '^pg_' and n.nspname <> 'information_schema' and c.relkind in ('r', 'p', 'm')`,
	} {
		if err := p.as(p.reader, query); err != nil {
			t.Errorf("%s as a member of dispatch_reader: %v", query, err)
		}
	}
}

// TestTheReadRoleHoldsUsageOnItsSchemaOfItsOwn: dispatch_reader holds USAGE on schema public by a
// grant of its own, so its member reads a granted column where PUBLIC holds no USAGE there, as on
// a server where a deployment took PUBLIC's away. The probe takes PUBLIC's USAGE away in its
// transaction first.
//
// Control, in the test: with dispatch_reader's own USAGE taken away too, the same read is refused
// with SQLSTATE 42501, so the read rests on that grant alone.
func TestTheReadRoleHoldsUsageOnItsSchemaOfItsOwn(t *testing.T) {
	t.Parallel()
	p := newReaderProbe(t, OpenLatestMigratedTestStore(t))
	p.exec("revoke usage on schema public from public")
	const read = "select key, status from public.issues limit 1"
	if err := p.as(p.reader, read); err != nil {
		t.Errorf("%s as a member of dispatch_reader, with no USAGE of PUBLIC on schema public: %v", read, err)
	}
	p.exec("revoke usage on schema public from dispatch_reader")
	if err := p.as(p.reader, read); !isPermissionDenied(err) {
		t.Errorf("control: %s with no USAGE of dispatch_reader or PUBLIC: %v, want permission denied (42501)", read, err)
	}
}

// TestTheRunnerGrantsTheReadRoleTheVersionTable: the runner makes schema_migrations, not a
// migration, so the runner grants dispatch_reader its columns (grantVersionTable), after the run's
// migrations: a member reads the version /healthz reports, on a database the runner migrated from
// empty, and the role still holds no table privilege there. The test runs the runner itself, not
// the template ladder's helper. The red of this test is the migration without that grant, which
// leaves the read refused.
func TestTheRunnerGrantsTheReadRoleTheVersionTable(t *testing.T) {
	t.Parallel()
	st := openEmptyTestStore(t)
	if err := st.migrate(t.Context(), migrationFiles); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	p := newReaderProbe(t, st)
	if err := p.as(p.reader, "select max(version), max(applied_at) from schema_migrations"); err != nil {
		t.Errorf("a member of dispatch_reader reads schema_migrations after the runner's migrate: %v", err)
	}
	if faults := p.strings(readerGrantFaults); len(faults) > 0 {
		t.Errorf("after the runner's grant, dispatch_reader holds privileges that reach later columns or write: %q", faults)
	}
}

// TestABootWithTheVersionTableGrantedWritesNoCatalogRow: a migrate that finds dispatch_reader
// granted every column of schema_migrations grants nothing again, so a boot with no migration to
// apply writes no row of pg_attribute, as a boot before grantVersionTable wrote none. A GRANT that
// changes nothing still rewrites each column's row, a write-ahead log write on each boot and on
// each clone of a test template. The read is the xmin of the version table's column rows.
//
// Control, in the test: with one column's grant taken away, the next migrate writes its row again
// and the role reads it.
func TestABootWithTheVersionTableGrantedWritesNoCatalogRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openEmptyTestStore(t)
	if err := st.migrate(ctx, migrationFiles); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	rows := func() string {
		var got string
		if err := st.Pool.QueryRow(ctx, `select string_agg(a.attname || '=' || a.xmin::text, ' ' order by a.attnum)
			from pg_attribute a where a.attrelid = 'schema_migrations'::regclass and a.attnum > 0 and not a.attisdropped`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	before := rows()
	if err := st.migrate(ctx, migrationFiles); err != nil {
		t.Fatalf("migrate again: %v", err)
	}
	if after := rows(); after != before {
		t.Errorf("a migrate with nothing to apply rewrote the version table's column rows: before %s, after %s", before, after)
	}

	if _, err := st.Pool.Exec(ctx, "revoke select (version) on schema_migrations from dispatch_reader"); err != nil {
		t.Fatal(err)
	}
	revoked := rows()
	if err := st.migrate(ctx, migrationFiles); err != nil {
		t.Fatalf("migrate after the revoke: %v", err)
	}
	if again := rows(); again == revoked {
		t.Errorf("control: with version's grant taken away, the next migrate wrote no column row (%s)", again)
	}
	var readable bool
	if err := st.Pool.QueryRow(ctx, "select has_column_privilege('dispatch_reader', 'schema_migrations', 'version', 'SELECT')").Scan(&readable); err != nil || !readable {
		t.Errorf("control: after the next migrate dispatch_reader reads version: %v (%v)", readable, err)
	}
}
