package store

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

type relationshipReadColumns struct {
	relation string
	columns  string
}

type relationshipReadMigration struct {
	name            string
	grants          []relationshipReadColumns
	control         relationshipReadColumns
	existingColumns bool
}

func testRelationshipReadMigrations(t *testing.T, version int, migrations []relationshipReadMigration) {
	t.Helper()
	ctx := testwait.Context(t)
	database := openContentReaderGrantStore(t)
	var exists bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader')`).Scan(&exists); err != nil || exists {
		t.Fatalf("the private reader-grant server already has dispatch_reader: exists = %t, %v", exists, err)
	}
	if err := migrateSubset(t, ctx, database, migrationFiles, func(v int) bool {
		return v >= 20261225163050 && v <= version
	}); err != nil {
		t.Fatal(err)
	}

	for _, present := range []bool{false, true} {
		name := "role_absent"
		if present {
			name = "existing_column_reader"
		}
		t.Run(name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			exec := func(statement string) {
				t.Helper()
				if _, err := tx.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if present {
				exec(`create role dispatch_reader login nosuperuser nocreatedb nocreaterole noinherit noreplication nobypassrls`)
				exec(`grant dispatch_reader to current_user with set true, inherit false`)
				exec(`grant usage on schema public to dispatch_reader`)
				exec(`grant select (repo) on public.branch_commits to dispatch_reader`)
			}
			exec(`insert into public.branch_commits (repo, branch, sha, on_branch) values ('acme/read-grants', 'main', 'reader-head', true)`)
			exec(`insert into public.merge_bot_judgements (repo, judgement) values ('acme/read-grants', 19)`)
			exec(`insert into public.merge_window_queues (repo, read_at, entries)
				values ('acme/read-grants', '2026-12-25T19:00:00Z', '[{"number":7,"head":"reader-head","state":"QUEUED"}]')`)
			exec(`insert into public.backlink_counts (target_kind, target_id, definition, storage, count, keys, deltas, counted_at)
				values ('ask', 'reader-count', 'reader-definition', 'reader-storage', 0, '{}', '{}', now())
				on conflict (target_kind, target_id) do nothing`)

			for _, migration := range migrations {
				for _, grant := range migration.grants {
					assertRelationshipReadColumnsExist(t, ctx, tx, grant, migration.existingColumns)
				}
			}
			before := relationshipReadAuthority(t, ctx, tx)
			wantACL := []string{}
			if present {
				wantACL = append(wantACL, "branch_commits.repo:SELECT:false")
				assertRelationshipReadAuthority(t, ctx, tx, wantACL)
			}
			for _, migration := range migrations {
				text, err := migrationFiles.ReadFile("migrations/" + migration.name)
				if err != nil {
					t.Fatal(err)
				}
				if err := pgmigrate.Exec(ctx, tx, pgmigrate.Migration{Name: migration.name, SQL: string(text)}, nil); err != nil {
					t.Fatalf("apply %s: %v", migration.name, err)
				}
				for _, grant := range migration.grants {
					assertRelationshipReadColumnsExist(t, ctx, tx, grant, true)
					if !present {
						continue
					}
					for _, column := range strings.Split(grant.columns, ", ") {
						var allowed bool
						if err := tx.QueryRow(ctx, `select has_column_privilege('dispatch_reader', $1, $2, 'SELECT')`,
							"public."+grant.relation, column).Scan(&allowed); err != nil || !allowed {
							t.Fatalf("%s: SELECT on %s.%s = %t, %v", migration.name, grant.relation, column, allowed, err)
						}
						wantACL = append(wantACL, grant.relation+"."+column+":SELECT:false")
					}
					owner, err := relationshipReadValues(ctx, tx, grant, false)
					if err != nil {
						t.Fatal(err)
					}
					reader, err := relationshipReadValues(ctx, tx, grant, true)
					if err != nil || !reflect.DeepEqual(reader, owner) {
						t.Fatalf("%s: reader SELECT %s from %s = %v, %v; owner = %v", migration.name, grant.columns, grant.relation, reader, err, owner)
					}
				}
				if got := relationshipReadAuthority(t, ctx, tx); !slices.Equal(got, before) {
					t.Fatalf("%s changed role attributes, membership, ownership, default privileges or owner-run function access:\nbefore %v\nafter %v", migration.name, before, got)
				}
				if present {
					assertRelationshipReadAuthority(t, ctx, tx, wantACL)
				} else if err := tx.QueryRow(ctx, `select exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader')`).Scan(&exists); err != nil || exists {
					t.Fatalf("%s created the absent read role: exists = %t, %v", migration.name, exists, err)
				}
			}
			if !present {
				return
			}
			if values, err := relationshipReadValues(ctx, tx, relationshipReadColumns{"branch_commits", "repo"}, true); err != nil || !reflect.DeepEqual(values, []any{"acme/read-grants"}) {
				t.Fatalf("preexisting column grant returned %v, %v", values, err)
			}
			exec(`create table public.relationship_read_future (value text)`)
			exec(`alter table public.branch_commits add column relationship_read_future text`)
			assertRelationshipReadAuthority(t, ctx, tx, wantACL)
			for _, future := range []relationshipReadColumns{
				{"relationship_read_future", "value"},
				{"branch_commits", "relationship_read_future"},
			} {
				if _, err := relationshipReadValues(ctx, tx, future, true); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
					t.Fatalf("reader SELECT from future field %s.%s = %v, want SQLSTATE 42501", future.relation, future.columns, err)
				}
			}
			for _, withheld := range []relationshipReadColumns{
				{"agent_tokens", "token_hash"},
				{"agent_read_tokens", "token_hash"},
				{"push_subscriptions", "endpoint"},
				{"push_subscriptions", "p256dh"},
				{"push_subscriptions", "auth"},
			} {
				if _, err := relationshipReadValues(ctx, tx, withheld, true); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
					t.Fatalf("reader SELECT from withheld field %s.%s = %v, want SQLSTATE 42501", withheld.relation, withheld.columns, err)
				}
			}
			for _, migration := range migrations {
				t.Run("revoked_"+migration.control.relation, func(t *testing.T) {
					control, err := tx.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = control.Rollback(context.Background()) }()
					grant := migration.control
					if _, err := control.Exec(ctx, "revoke select ("+grant.columns+") on "+pgx.Identifier{"public", grant.relation}.Sanitize()+" from dispatch_reader"); err != nil {
						t.Fatal(err)
					}
					var allowed bool
					if err := control.QueryRow(ctx, `select has_column_privilege('dispatch_reader', $1, $2, 'SELECT')`,
						"public."+grant.relation, grant.columns).Scan(&allowed); err != nil || allowed {
						t.Fatalf("revoked grant is still effective: %t, %v", allowed, err)
					}
					if _, err := relationshipReadValues(ctx, control, grant, true); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
						t.Fatalf("SELECT after revoking %s.%s = %v, want SQLSTATE 42501", grant.relation, grant.columns, err)
					}
				})
			}
		})
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader')`).Scan(&exists); err != nil || exists {
			t.Fatalf("rolled-back fixture leaked dispatch_reader: exists = %t, %v", exists, err)
		}
	}
}

func assertRelationshipReadColumnsExist(t *testing.T, ctx context.Context, tx pgx.Tx, grant relationshipReadColumns, present bool) {
	t.Helper()
	columns := strings.Split(grant.columns, ", ")
	var count int
	if err := tx.QueryRow(ctx, `select count(*) from pg_catalog.pg_attribute
		where attrelid = to_regclass($1) and attname = any($2::text[]) and attnum > 0 and not attisdropped`,
		"public."+grant.relation, columns).Scan(&count); err != nil {
		t.Fatal(err)
	}
	want := 0
	if present {
		want = len(columns)
	}
	if count != want {
		t.Fatalf("introduced columns %s.(%s): found %d, want %d", grant.relation, grant.columns, count, want)
	}
}

func relationshipReadValues(ctx context.Context, tx pgx.Tx, grant relationshipReadColumns, reader bool) ([]any, error) {
	probe, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = probe.Rollback(context.Background()) }()
	if reader {
		if _, err := probe.Exec(ctx, `set local role dispatch_reader`); err != nil {
			return nil, err
		}
	}
	rows, err := probe.Query(ctx, "select "+grant.columns+" from "+pgx.Identifier{"public", grant.relation}.Sanitize()+" limit 1")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var values []any
	for rows.Next() {
		values, err = rows.Values()
		if err != nil {
			return nil, err
		}
	}
	return values, rows.Err()
}

func relationshipReadAuthority(t *testing.T, ctx context.Context, tx pgx.Tx) []string {
	t.Helper()
	var state []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(value order by value), '{}') from (
		select 'role:' || row_to_json(r)::text as value from pg_catalog.pg_roles r where rolname = 'dispatch_reader'
		union all
		select 'membership:' || row_to_json(m)::text from pg_catalog.pg_auth_members m
		where (select oid from pg_catalog.pg_roles where rolname = 'dispatch_reader') in (m.roleid, m.member)
		union all
		select 'default:' || row_to_json(d)::text from pg_catalog.pg_default_acl d
		union all
		select 'owner:' || row_to_json(d)::text from pg_catalog.pg_shdepend d
		where d.refclassid = 'pg_catalog.pg_authid'::regclass and d.deptype = 'o'
		and d.refobjid = (select oid from pg_catalog.pg_roles where rolname = 'dispatch_reader')
		union all
		select 'execute:' || p.oid::text from pg_catalog.pg_proc p cross join pg_catalog.pg_roles r
		where p.pronamespace = 'public'::regnamespace and p.prosecdef and r.rolname = 'dispatch_reader'
		and has_function_privilege(r.oid, p.oid, 'EXECUTE')
	) s`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func assertRelationshipReadAuthority(t *testing.T, ctx context.Context, tx pgx.Tx, want []string) {
	t.Helper()
	var broad []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(value order by value), '{}') from (
		select 'table:' || c.relname as value from pg_catalog.pg_class c
		where c.relnamespace = 'public'::regnamespace
		and case when c.relkind in ('r', 'p', 'v', 'm', 'f')
			then has_table_privilege('dispatch_reader', c.oid, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')
				or has_any_column_privilege('dispatch_reader', c.oid, 'INSERT, UPDATE, REFERENCES')
			else false end
		union all
		select 'sequence:' || c.relname from pg_catalog.pg_class c
		where c.relnamespace = 'public'::regnamespace
		and case when c.relkind = 'S'
			then has_sequence_privilege('dispatch_reader', c.oid, 'USAGE, SELECT, UPDATE')
			else false end
		union all
		select 'function:' || p.oid::text from pg_catalog.pg_proc p,
			lateral pg_catalog.aclexplode(p.proacl) a
		where p.pronamespace = 'public'::regnamespace
		and a.grantee = (select oid from pg_catalog.pg_roles where rolname = 'dispatch_reader')
		union all
		select 'schema:create' where has_schema_privilege('dispatch_reader', 'public', 'CREATE')
		union all
		select 'database:create' where has_database_privilege('dispatch_reader', current_database(), 'CREATE')
	) s`).Scan(&broad); err != nil {
		t.Fatal(err)
	}
	if len(broad) != 0 {
		t.Fatalf("read login gained authority beyond named-column SELECT: %v", broad)
	}
	var got []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(c.relname || '.' || a.attname || ':' || p.privilege_type || ':' || p.is_grantable::text
		order by c.relname, a.attname, p.privilege_type, p.is_grantable), '{}')
		from pg_catalog.pg_class c join pg_catalog.pg_attribute a on a.attrelid = c.oid,
		lateral pg_catalog.aclexplode(a.attacl) p
		where c.relnamespace = 'public'::regnamespace and a.attnum > 0 and not a.attisdropped
		and p.grantee = (select oid from pg_catalog.pg_roles where rolname = 'dispatch_reader')`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	want = slices.Clone(want)
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("read login column ACLs = %v; want %v", got, want)
	}
}
