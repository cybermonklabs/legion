package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestRowSecurityPoliciesKeepCanonicalNoneAndServerAccess(t *testing.T) {
	tx, other := rowSecurityPolicyTransaction(t)
	for _, name := range []string{"people", "request_keys"} {
		relation := pgx.Identifier{"public", name}
		readerExec(t, tx, "create table "+relation.Sanitize()+" (marker text primary key); insert into "+relation.Sanitize()+" values ('seed')")
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, name)
		if err != nil {
			t.Fatal(err)
		}
		ddl, err := rowSecurityPoliciesSQL(relation, metadata.Policies)
		if err != nil {
			t.Fatal(err)
		}
		readerExec(t, tx, ddl)
		readerExec(t, tx, "grant select, insert, update, delete on "+relation.Sanitize()+" to "+pgx.Identifier{other}.Sanitize())
	}
	for _, role := range []string{"none", pgx.Identifier{other}.Sanitize()} {
		readerExec(t, tx, "set local role "+role)
		for _, name := range []string{"people", "request_keys"} {
			relation := pgx.Identifier{"public", name}.Sanitize()
			readerWantStrings(t, tx, "select marker from "+relation+" order by marker", []string{"seed"})
			for _, statement := range []string{
				"insert into " + relation + " values ('compatibility')",
				"update " + relation + " set marker = 'changed' where marker = 'compatibility'",
				"delete from " + relation + " where marker = 'changed'",
			} {
				rowSecurityPolicyWantAffected(t, tx, statement, 1)
			}
		}
	}
	readerExec(t, tx, "set local role dispatch_app")
	readerWantStrings(t, tx, "select marker from public.people order by marker", []string{"seed"})
	for _, statement := range []string{
		"insert into public.people values ('request')",
		"update public.people set marker = 'changed' where marker = 'request'",
		"delete from public.people where marker = 'changed'",
	} {
		rowSecurityPolicyWantAffected(t, tx, statement, 1)
	}
	readerExec(t, tx, "select set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_sees', 'PUB,PRIV', true), set_config('dispatch.viewer_person', 'owner', true)")
	readerWantStrings(t, tx, "select marker from public.request_keys order by marker", nil)
	readerDenied(t, tx, "insert into public.request_keys values ('request')")
	rowSecurityPolicyWantAffected(t, tx, "update public.request_keys set marker = 'leaked'", 0)
	rowSecurityPolicyWantAffected(t, tx, "delete from public.request_keys", 0)
	readerExec(t, tx, "set local role none")
	readerWantStrings(t, tx, "select marker from public.request_keys order by marker", []string{"seed"})
}

func TestRowSecurityPoliciesPreserveSpecializedCommandsAndRoles(t *testing.T) {
	tx, other := rowSecurityPolicyTransaction(t)
	schema := `policy "schema`
	relation := pgx.Identifier{schema, `policy "records`}
	readerExec(t, tx, "create schema "+pgx.Identifier{schema}.Sanitize()+"; grant usage on schema "+pgx.Identifier{schema}.Sanitize()+" to dispatch_app, "+pgx.Identifier{other}.Sanitize())
	readerExec(t, tx, "create table "+relation.Sanitize()+" (marker text primary key); insert into "+relation.Sanitize()+" values ('visible'), ('blocked'), ('hidden'); grant select, insert, update, delete on "+relation.Sanitize()+" to dispatch_app, "+pgx.Identifier{other}.Sanitize())
	policies := []RowSecurityPolicy{
		{Name: `read "rows`, Command: "SELECT", Permissive: true, Roles: []string{"dispatch_app", other}, Using: "marker <> 'hidden'"},
		{Name: `restrict "rows`, Command: "SELECT", Roles: []string{"dispatch_app"}, Using: "marker <> 'blocked'"},
		{Name: `insert "rows`, Command: "INSERT", Permissive: true, Roles: []string{"dispatch_app"}, WithCheck: "marker like 'allowed:%'"},
	}
	ddl, err := rowSecurityPoliciesSQL(relation, policies)
	if err != nil {
		t.Fatal(err)
	}
	readerExec(t, tx, ddl)
	statement := "select marker from " + relation.Sanitize() + " order by marker"
	readerExec(t, tx, "set local role dispatch_app")
	want := []string{"visible"}
	readerWantStrings(t, tx, statement, want)
	for _, control := range []struct {
		name string
		sql  string
	}{
		{"wrong-role", "alter policy " + pgx.Identifier{policies[0].Name}.Sanitize() + " on " + relation.Sanitize() + " to " + pgx.Identifier{other}.Sanitize()},
		{"broadened-predicate", "alter policy " + pgx.Identifier{policies[0].Name}.Sanitize() + " on " + relation.Sanitize() + " using (true)"},
	} {
		t.Run(control.name, func(t *testing.T) {
			readerExec(t, tx, "savepoint policy_control; set local role none")
			readerExec(t, tx, control.sql)
			readerExec(t, tx, "set local role dispatch_app")
			rows, err := tx.Query(t.Context(), statement)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if slices.Equal(got, want) {
				t.Errorf("%s left request-visible rows at %v; the consumer did not detect the policy change", control.name, got)
			}
			readerExec(t, tx, "rollback to savepoint policy_control; release savepoint policy_control")
		})
	}
	rowSecurityPolicyWantAffected(t, tx, "insert into "+relation.Sanitize()+" values ('allowed:request')", 1)
	readerDenied(t, tx, "insert into "+relation.Sanitize()+" values ('wrong-writer')")
	rowSecurityPolicyWantAffected(t, tx, "update "+relation.Sanitize()+" set marker = 'allowed:changed' where marker = 'visible'", 0)
	rowSecurityPolicyWantAffected(t, tx, "delete from "+relation.Sanitize()+" where marker = 'visible'", 0)
	readerExec(t, tx, "set local role "+pgx.Identifier{other}.Sanitize())
	readerWantStrings(t, tx, statement, []string{"allowed:request", "blocked", "visible"})
	readerDenied(t, tx, "insert into "+relation.Sanitize()+" values ('allowed:other')")
	readerExec(t, tx, "set local role none")
	readerWantStrings(t, tx, statement, []string{"allowed:request", "blocked", "hidden", "visible"})
}

func TestRowSecurityPoliciesEnableOnlyAndMissingSubsetKeepInstalledPolicies(t *testing.T) {
	tx, _ := rowSecurityPolicyTransaction(t)
	relation := pgx.Identifier{"pg_temp", `existing "policies`}
	readerExec(t, tx, "create temporary table "+relation.Sanitize()+" (marker text primary key); insert into "+relation.Sanitize()+" values ('visible'), ('hidden'); grant select, insert, update, delete on "+relation.Sanitize()+" to dispatch_app")
	readerExec(t, tx, "create policy existing_read on "+relation.Sanitize()+" for select to dispatch_app using (marker = 'visible')")
	ddl, err := rowSecurityPoliciesSQL(relation, nil)
	if err != nil {
		t.Fatal(err)
	}
	readerExec(t, tx, ddl)
	readerExec(t, tx, "set local role dispatch_app")
	statement := "select marker from " + relation.Sanitize() + " order by marker"
	readerWantStrings(t, tx, statement, []string{"visible"})
	readerDenied(t, tx, "insert into "+relation.Sanitize()+" values ('allowed:before')")
	readerExec(t, tx, "set local role none")
	ddl, err = rowSecurityPoliciesSQL(relation, []RowSecurityPolicy{
		{Name: "missing_insert", Command: "INSERT", Permissive: true, Roles: []string{"dispatch_app"}, WithCheck: "marker like 'allowed:%'"},
	})
	if err != nil {
		t.Fatal(err)
	}
	readerExec(t, tx, ddl)
	readerExec(t, tx, "set local role dispatch_app")
	rowSecurityPolicyWantAffected(t, tx, "insert into "+relation.Sanitize()+" values ('allowed:after')", 1)
	readerDenied(t, tx, "insert into "+relation.Sanitize()+" values ('wrong-writer')")
	readerWantStrings(t, tx, statement, []string{"visible"})
	readerExec(t, tx, "set local role none")
	readerWantStrings(t, tx, statement, []string{"allowed:after", "hidden", "visible"})
}

func TestRowSecurityPoliciesRejectInvalidMetadataWithoutPartialSQL(t *testing.T) {
	valid := RowSecurityPolicy{Name: "valid", Command: "ALL", Permissive: true, Roles: []string{"dispatch_app"}, Using: "true", WithCheck: "true"}
	for _, test := range []struct {
		name     string
		relation pgx.Identifier
	}{
		{"missing-relation", nil},
		{"empty-relation", pgx.Identifier{"public", ""}},
		{"empty-schema", pgx.Identifier{"", "records"}},
		{"too-many-components", pgx.Identifier{"database", "public", "records"}},
		{"long-relation", pgx.Identifier{"public", strings.Repeat("r", pgMaxIdentifierBytes+1)}},
		{"nul-relation", pgx.Identifier{"public", "rec\x00ords"}},
		{"invalid-encoding", pgx.Identifier{"public", "rec\xffords"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ddl, err := rowSecurityPoliciesSQL(test.relation, []RowSecurityPolicy{valid})
			if err == nil || ddl != "" {
				t.Fatalf("invalid relation returned SQL %q and error %v, want no SQL and a refusal", ddl, err)
			}
		})
	}
	for _, test := range []struct {
		name   string
		change func(*RowSecurityPolicy)
	}{
		{"empty-name", func(p *RowSecurityPolicy) { p.Name = "" }},
		{"long-name", func(p *RowSecurityPolicy) { p.Name = strings.Repeat("p", pgMaxIdentifierBytes+1) }},
		{"nul-name", func(p *RowSecurityPolicy) { p.Name = "pol\x00icy" }},
		{"duplicate-name", func(p *RowSecurityPolicy) { p.Name = valid.Name }},
		{"unknown-command", func(p *RowSecurityPolicy) { p.Command = "TRUNCATE" }},
		{"empty-roles", func(p *RowSecurityPolicy) { p.Roles = nil }},
		{"empty-role", func(p *RowSecurityPolicy) { p.Roles = []string{""} }},
		{"long-role", func(p *RowSecurityPolicy) { p.Roles = []string{strings.Repeat("r", pgMaxIdentifierBytes+1)} }},
		{"nul-role", func(p *RowSecurityPolicy) { p.Roles = []string{"ro\x00le"} }},
		{"insert-using", func(p *RowSecurityPolicy) { p.Command = "INSERT" }},
		{"select-check", func(p *RowSecurityPolicy) { p.Command = "SELECT" }},
		{"delete-check", func(p *RowSecurityPolicy) { p.Command = "DELETE" }},
		{"blank-using", func(p *RowSecurityPolicy) { p.Using = " \n\t" }},
		{"blank-check", func(p *RowSecurityPolicy) { p.WithCheck = " \n\t" }},
		{"nul-predicate", func(p *RowSecurityPolicy) { p.Using = "true\x00" }},
		{"invalid-predicate-encoding", func(p *RowSecurityPolicy) { p.WithCheck = "true\xff" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalid := valid
			invalid.Name = "invalid"
			test.change(&invalid)
			ddl, err := rowSecurityPoliciesSQL(pgx.Identifier{"public", "records"}, []RowSecurityPolicy{valid, invalid})
			if err == nil || ddl != "" {
				t.Fatalf("invalid policy returned SQL %q and error %v, want no SQL and a refusal", ddl, err)
			}
		})
	}
}

func rowSecurityPolicyTransaction(t *testing.T) (pgx.Tx, string) {
	t.Helper()
	database := openEmptyTestStore(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	readerExec(t, tx, viewerFunctionTablesSQL)
	for _, path := range []string{"migrations/20261225163000_request_roles.up.sql", "migrations/20261225163001_viewer_functions.up.sql"} {
		ddl, err := migrationFiles.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		readerExec(t, tx, string(ddl))
	}
	other := `policy "reader_` + randomDatabaseSuffix(t)
	quoted := pgx.Identifier{other}.Sanitize()
	readerExec(t, tx, "create role "+quoted+" nologin nosuperuser nobypassrls noinherit; grant "+quoted+" to current_user with set true, inherit false; grant usage on schema public to "+quoted)
	return tx, other
}

func rowSecurityPolicyWantAffected(t *testing.T, tx pgx.Tx, statement string, want int64) {
	t.Helper()
	tag, err := tx.Exec(t.Context(), statement)
	if err != nil || tag.RowsAffected() != want {
		t.Fatalf("%s affected %d rows with error %v, want %d rows", statement, tag.RowsAffected(), err, want)
	}
}
