package store

import (
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestGuardDirectRoleUserAndDatabaseSchemaSettingsUseDisposableAuthority(t *testing.T) {
	t.Parallel()
	admin := isolatedTemplateAdmin(t)
	template, err := Open(t.Context(), testdb.DatabaseOn(t, admin.String(), "", "dispatch_test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(template.Pool.Close)
	withTestDeadline(t, template)
	if err := template.migrate(t.Context(), guardBase()); err != nil {
		t.Fatalf("migrate the isolated guard template through things: %v", err)
	}
	rig := guardRig{admin: admin, template: template.Pool.Config().ConnConfig.Database, open: openTemplateCopy}
	template.Pool.Close()
	searchPathFix := guardBeforeMerge + anySizeFixOf(t, "alter role ib_role set search_path to pg_catalog")
	for _, target := range []struct{ name, command string }{
		{name: "role", command: "alter role {role}"},
		{name: "user", command: "ALTER USER {role}"},
		{name: "role_in_database", command: "alter role {role} in database {database}"},
		{name: "user_in_database", command: "ALTER USER {role} IN DATABASE {database}"},
		{name: "database", command: "alter database {database}"},
	} {
		for _, setting := range []struct {
			name, clause string
			refused      bool
		}{
			{name: "schema_alias", clause: "SET SCHEMA 'pg_catalog'", refused: true},
			{name: "canonical_search_path", clause: "set search_path to pg_catalog", refused: true},
			{name: "ordinary_timeout", clause: "set statement_timeout to '7s'"},
		} {
			t.Run(target.name+"/"+setting.name, func(t *testing.T) {
				role, quotedRole := guardRole(t, rig)
				database := ""
				if strings.Contains(target.command, "{database}") {
					disposable, err := url.Parse(testdb.DatabaseOn(t, rig.admin.String(), "", "ib_setting"))
					if err != nil {
						t.Fatal(err)
					}
					database = strings.TrimPrefix(disposable.Path, "/")
				}
				command := strings.NewReplacer("{role}", quotedRole, "{database}", pgx.Identifier{database}.Sanitize()).Replace(target.command)
				input := guardRow{pending: []string{"create table marker_direct_schema (v integer)", command + " " + setting.clause}}
				if setting.refused {
					input.refused = []string{searchPathFix}
				}
				outcome := rig.run(t, input)
				outcome.check(t, input)
				outcome.requireFilesKept(t)
				var versions, markers, sourceRows, paths, timeouts int
				if err := outcome.store.Pool.QueryRow(t.Context(), `select
					(select count(*) from schema_migrations where version >= 200),
					(select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = 'marker_direct_schema'),
					(select count(*) from public.things),
					count(*) filter (where lower(split_part(v.setting, '=', 1)) = 'search_path'),
					count(*) filter (where v.setting = 'statement_timeout=7s')
					from pg_db_role_setting s cross join lateral unnest(s.setconfig) v(setting)
					where s.setrole = (case when $3::text = 'database' then 0::oid else (select oid from pg_roles where rolname = $1) end)
						and s.setdatabase = (case when $3::text in ('role', 'user') then 0::oid else (select oid from pg_database where datname = $2) end)`,
					role, database, target.name).Scan(&versions, &markers, &sourceRows, &paths, &timeouts); err != nil {
					t.Fatal(err)
				}
				wantVersions, wantMarkers, wantTimeouts := 0, 0, 0
				if !setting.refused {
					wantVersions, wantMarkers, wantTimeouts = 2, 1, 1
				}
				if versions != wantVersions || markers != wantMarkers || sourceRows != 100 || paths != 0 || timeouts != wantTimeouts {
					t.Errorf("direct setting left versions=%d markers=%d source rows=%d search paths=%d timeouts=%d; want %d, %d, 100, 0, %d",
						versions, markers, sourceRows, paths, timeouts, wantVersions, wantMarkers, wantTimeouts)
				}
			})
		}
	}
}
