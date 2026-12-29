package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func TestRepositoryGraphWorkflowPoliciesRejectHiddenRows(t *testing.T) {
	t.Parallel()
	names := relationshipSurfaceRelations(t)
	database := openTestStore(t)
	relationshipCatalog(t, database, names)
	relationshipSeed(t, database, names)
	for _, name := range names {
		table := RowSecurityClasses[name]
		if table.View || table.Class == RowSecurityNone {
			continue
		}
		t.Run(name, func(t *testing.T) {
			relation := pgx.Identifier{"public", name}.Sanitize()
			if table.Class == RowSecurityBeside {
				if name != "pull_request_link_reads" {
					t.Fatalf("no rows are stored here to prove who reads %s", name)
				}
				inRolledBack(t, database, func(tx pgx.Tx) {
					seedLinkReads(t, tx)
					seedHiddenNeighbours(t, tx)
					for _, problem := range linkReadProblems(t, tx) {
						t.Error(problem)
					}
				})
				return
			}
			if table.Class == RowSecurityServer {
				tx := relationshipProbeTransaction(t, database)
				relationshipSetViewer(t, tx, relationshipPolicyCase{person: "reader", open: true})
				var readable bool
				if err := tx.QueryRow(t.Context(), `select has_table_privilege('dispatch_app', $1::regclass, 'SELECT')`, relation).Scan(&readable); err != nil {
					t.Fatal(err)
				}
				var count int
				err := tx.QueryRow(t.Context(), `select count(*) from `+relation).Scan(&count)
				if !readable {
					if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
						t.Fatalf("server-work relation without a right answered %d rows (%v), want SQLSTATE 42501", count, err)
					}
					return
				}
				if err != nil || count != 0 {
					t.Fatalf("server-work relation exposed %d rows: %v", count, err)
				}
				return
			}
			cases := relationshipPolicyCases(table, RowSecurityClasses.HoldsOwner(name))
			var alwaysPlaced bool
			if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_attribute
				where attrelid = $1::regclass and attname = $2 and attnotnull)`, relation, table.KeyColumn()).Scan(&alwaysPlaced); err != nil {
				t.Fatal(err)
			}
			if alwaysPlaced {
				cases = slices.DeleteFunc(cases, func(test relationshipPolicyCase) bool { return test.project == "" })
			}
			for _, test := range cases {
				t.Run(test.name, func(t *testing.T) {
					tx := relationshipProbeTransaction(t, database)
					if test.open && test.target == "SECRET" {
						if _, err := tx.Exec(t.Context(), `update projects set visibility = 'private' where key = 'SECRET'`); err != nil {
							t.Fatalf("make SECRET private: %v", err)
						}
					}
					place := relationshipStageKeys(t, tx, name, test)
					relationshipSetViewer(t, tx, test)
					var role string
					var count int
					if err := tx.QueryRow(t.Context(), `select current_user::text, count(*) from `+relation+` where ctid = $1::tid`, place).Scan(&role, &count); err != nil {
						t.Fatal(err)
					}
					if role != RequestRole || count != test.want {
						t.Fatalf("raw %s as %s read %d rows, want %d", name, role, count, test.want)
					}
					if test.want == 0 {
						keyCol := pgx.Identifier{RowSecurityClasses.KeyColumns(name)[0]}.Sanitize()
						for _, statement := range []string{
							`update ` + relation + ` set ` + keyCol + ` = ` + keyCol + ` where ctid = $1::tid`,
							`delete from ` + relation + ` where ctid = $1::tid`,
						} {
							tag, err := tx.Exec(t.Context(), statement, place)
							if err != nil || tag.RowsAffected() != 0 {
								t.Errorf("hidden raw write affected %d rows: %v", tag.RowsAffected(), err)
							}
						}
					}
				})
			}
			if table.sourceRuled() && len(table.Targets) == 0 {
				return
			}
			t.Run("with-check-refuses-hidden-write", func(t *testing.T) {
				tx := relationshipProbeTransaction(t, database)
				place := relationshipStageKeysKeepingTriggersDisabled(t, tx, name, relationshipPolicyCase{
					project: "SURFACE",
					target:  "SURFACE",
					person:  "reader",
				})
				relationshipSetViewer(t, tx, relationshipPolicyCase{person: "reader"})
				keyCol, hidden := pgx.Identifier{RowSecurityClasses.KeyColumns(name)[0]}.Sanitize(), "'SECRET'"
				if table.sourceRuled() {
					hidden = "'{SECRET}'"
				}
				_, err := tx.Exec(t.Context(), `update `+relation+` set `+keyCol+` = `+hidden+` where ctid = $1::tid`, place)
				if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
					t.Fatalf("writing a hidden project key on %s answered %v, want SQLSTATE 42501", name, err)
				}
			})
		})
	}
}

func TestRelationshipPoliciesKeepExistingLoginAccess(t *testing.T) {
	t.Parallel()
	names := relationshipSurfaceRelations(t)
	database := openTestStore(t)
	relationshipCatalog(t, database, names)
	relationshipSeed(t, database, names)
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'SECRET'`); err != nil {
		t.Fatalf("make SECRET private: %v", err)
	}
	parent := t
	for _, login := range []struct {
		name    string
		limited bool
	}{
		{name: "dump", limited: false},
		{name: "read", limited: true},
	} {
		t.Run(login.name, func(t *testing.T) {
			role := "relationship_" + login.name + "_" + randomDatabaseSuffix(t)
			quotedRole := pgx.Identifier{role}.Sanitize()
			if _, err := database.Pool.Exec(t.Context(), `create role `+quotedRole+` nologin nosuperuser nobypassrls`); err != nil {
				t.Fatal(err)
			}
			parent.Cleanup(func() { dropRoleAfterTestDatabase(parent, database, role) })
			if _, err := database.Pool.Exec(t.Context(), `
				grant `+quotedRole+` to current_user with set true;
				grant usage on schema public to `+quotedRole+`;
				grant select on all tables in schema public to `+quotedRole); err != nil {
				t.Fatal(err)
			}
			if login.limited {
				if _, err := database.Pool.Exec(t.Context(), `grant `+LimitedReaderRole+` to `+quotedRole); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range names {
				var whole, got []string
				query := `select coalesce(array_agg(to_jsonb(t)::text order by to_jsonb(t)::text), '{}') from ` + pgx.Identifier{"public", name}.Sanitize() + ` t`
				if err := database.Pool.QueryRow(t.Context(), query).Scan(&whole); err != nil {
					t.Fatal(err)
				}
				tx := relationshipProbeTransaction(t, database)
				if _, err := tx.Exec(t.Context(), `set local role `+quotedRole); err != nil {
					t.Fatal(err)
				}
				if err := tx.QueryRow(t.Context(), query).Scan(&got); err != nil || !slices.Equal(got, whole) {
					t.Errorf("%s login changed staged access to %s: got %d rows, want whole %d, error=%v", login.name, name, len(got), len(whole), err)
				}
				_ = tx.Rollback(t.Context())
			}
			if login.limited {
				rows, err := database.Pool.Query(t.Context(), `
					select p.oid::regprocedure::text
					from pg_proc p
					where p.pronamespace = 'public'::regnamespace and p.prosecdef
						and has_function_privilege($1, p.oid, 'EXECUTE')
						and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
					order by 1`, role)
				if err != nil {
					t.Fatal(err)
				}
				open, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil || len(open) != 0 {
					t.Errorf("read login may execute owner helpers %v: %v", open, err)
				}
			}
		})
	}
}
