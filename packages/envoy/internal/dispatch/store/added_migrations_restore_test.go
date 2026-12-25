package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	templateReaderRole    = "dispatch_seeded_reader"
	templateExistingRole  = "dispatch_seeded_existing"
	templateMemberRole    = "dispatch_seeded_membership"
	templateUnrelatedRole = "dispatch_seeded_unrelated"
	templateRolesLock     = "dispatch-seeded-template-roles"
)

type templateMembership struct {
	Role    string `json:"role"`
	Member  string `json:"member"`
	Admin   bool   `json:"admin"`
	Inherit bool   `json:"inherit"`
	Set     bool   `json:"set"`
}

type templateSetting struct {
	Login bool   `json:"login"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

func rolePolicyTemplateSet() fstest.MapFS {
	return craftedSet(map[string]string{
		"0001_t.up.sql": "create table t (c int primary key, k int not null, s int);\ninsert into t values (1, 10, 100), (-1, 20, 200);\n",
		"0002_role_policy.up.sql": "do $$ begin\n" +
			"if not exists (select from pg_roles where rolname = '" + templateReaderRole + "') then\n" +
			"create role " + templateReaderRole + " login createdb createrole connection limit 3 password 'fixture-not-a-secret';\nend if;\n" +
			"if not exists (select from pg_roles where rolname = '" + templateExistingRole + "') then\n" +
			"create role " + templateExistingRole + " nologin;\nend if;\n" +
			"if not exists (select from pg_roles where rolname = '" + templateMemberRole + "') then\n" +
			"create role " + templateMemberRole + " nologin;\nend if;\n" +
			"if not exists (select from pg_roles where rolname = '" + templateUnrelatedRole + "') then\n" +
			"create role " + templateUnrelatedRole + " nologin;\nend if;\nend $$;\n" +
			"grant " + templateMemberRole + " to " + templateReaderRole + " with admin false, inherit true, set false;\n" +
			"create policy t_read on t for select to " + templateReaderRole + ", " + templateExistingRole + " using (c > 0);\n" +
			"grant select (c) on t to " + templateReaderRole + ", " + templateExistingRole + ";\n" +
			"grant select (k) on t to " + templateMemberRole + ";\n" +
			"alter table t enable row level security;\n" +
			"do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '37s'); end $$;\n",
	})
}

func templateRoleDependencies(ctx context.Context, q pgmigrate.Querier) (seededTemplateMade, error) {
	var written seededTemplateMade
	var login string
	if err := q.QueryRow(ctx, "select current_user::text").Scan(&login); err != nil {
		return written, err
	}
	rows, err := q.Query(ctx, `select distinct r.rolname::text
		from pg_catalog.pg_shdepend d join pg_catalog.pg_roles r on r.oid = d.refobjid
		where d.dbid = (select oid from pg_catalog.pg_database where datname = current_database())
		and d.refclassid = 'pg_catalog.pg_authid'::regclass and d.deptype in ('a', 'i', 'r')
		and r.rolname <> current_user and r.oid >= 16384
		order by 1`)
	if err != nil {
		return written, fmt.Errorf("read the seeded template's policy and grant role dependencies: %w", err)
	}
	written.Roles, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return written, err
	}
	if len(written.Roles) != 0 {
		rows, err = q.Query(ctx, `select r.rolname::text, u.rolname::text, m.admin_option, m.inherit_option, m.set_option
			from pg_auth_members m join pg_roles r on r.oid = m.roleid join pg_roles u on u.oid = m.member
			order by r.rolname, u.rolname, m.grantor`)
		if err != nil {
			return written, err
		}
		edges, err := pgx.CollectRows(rows, pgx.RowToStructByPos[templateMembership])
		if err != nil {
			return written, err
		}
		roles := map[string]bool{}
		for _, role := range written.Roles {
			roles[role] = true
		}
		for changed := true; changed; {
			changed = false
			for _, edge := range edges {
				if !roles[edge.Role] && !roles[edge.Member] {
					continue
				}
				for _, role := range []string{edge.Role, edge.Member} {
					if role == login || strings.HasPrefix(role, "pg_") {
						return written, fmt.Errorf("unsupported seeded template: required membership %q to %q reaches the migrating login or a predefined role; restoring it would change existing cluster authority", edge.Role, edge.Member)
					}
					if !roles[role] {
						roles[role], changed = true, true
					}
				}
			}
		}
		written.Roles = slices.Sorted(maps.Keys(roles))
		for _, edge := range edges {
			if roles[edge.Role] && roles[edge.Member] && !slices.Contains(written.Memberships, edge) {
				for _, prior := range written.Memberships {
					if prior.Role == edge.Role && prior.Member == edge.Member {
						return written, fmt.Errorf("unsupported seeded template: required membership %q to %q has different options from different grantors", edge.Role, edge.Member)
					}
				}
				written.Memberships = append(written.Memberships, edge)
			}
		}
		var unsafe string
		if err := q.QueryRow(ctx, `select coalesce(string_agg(rolname, ', ' order by rolname), '') from pg_roles
			where rolname = any($1::text[]) and (rolsuper or rolbypassrls or rolreplication or not rolinherit)`, written.Roles).Scan(&unsafe); err != nil {
			return written, err
		}
		if unsafe != "" {
			return written, fmt.Errorf("unsupported seeded template: policy/ACL roles %s need SUPERUSER, BYPASSRLS, REPLICATION or NOINHERIT semantics that NOLOGIN placeholders cannot preserve safely", unsafe)
		}
	}
	rows, err = q.Query(ctx, `select coalesce(r.rolname::text, ''), s.setdatabase = 0, s.setrole = 0, x.setting
		from pg_db_role_setting s left join pg_roles r on r.oid = s.setrole
		cross join lateral unnest(s.setconfig) x(setting)
		where (s.setdatabase = 0 and (s.setrole = 0 or r.rolname = current_user or r.rolname = any($1::text[])))
		or (s.setdatabase = (select oid from pg_database where datname = current_database()))
		order by s.setrole, x.setting`, written.Roles)
	if err != nil {
		return written, err
	}
	type settingRow struct {
		Role   string
		Global bool
		All    bool
		Text   string
	}
	settings, err := pgx.CollectRows(rows, pgx.RowToStructByPos[settingRow])
	if err != nil {
		return written, err
	}
	for _, setting := range settings {
		if setting.Global || !setting.All && setting.Role != login {
			return written, fmt.Errorf("unsupported seeded template: role %q has a global or another role's database-specific default; copying it would change existing cluster authority", setting.Role)
		}
		name, value, ok := strings.Cut(setting.Text, "=")
		if !ok {
			return written, fmt.Errorf("the seeded template's default %q is not name=value", setting.Text)
		}
		written.Settings = append(written.Settings, templateSetting{Login: !setting.All, Name: name, Value: value})
	}
	return written, nil
}

func ensureTemplateRoles(ctx context.Context, admin url.URL, written seededTemplateMade) error {
	if len(written.Roles) == 0 && len(written.Memberships) == 0 {
		return nil
	}
	admin.Path = "/postgres"
	conn, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		return fmt.Errorf("connect to prepare the seeded template's roles: %w", err)
	}
	defer conn.Close(context.Background())
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 0))", templateRolesLock); err != nil {
			return err
		}
		created := map[string]bool{}
		for _, role := range written.Roles {
			var exists, safe bool
			if err := tx.QueryRow(ctx, `select exists (select from pg_roles where rolname = $1),
				coalesce((select not rolsuper and not rolbypassrls and not rolreplication and rolinherit from pg_roles where rolname = $1), true)`, role).Scan(&exists, &safe); err != nil {
				return err
			}
			if !safe {
				return fmt.Errorf("unsupported seeded template: existing role %q has incompatible SUPERUSER, BYPASSRLS, REPLICATION or NOINHERIT semantics", role)
			}
			if !exists {
				if _, err := tx.Exec(ctx, "create role "+pgx.Identifier{role}.Sanitize()+" nologin"); err != nil {
					return fmt.Errorf("create the seeded template's role %q as NOLOGIN: %w", role, err)
				}
				created[role] = true
			}
		}
		for _, edge := range written.Memberships {
			rows, err := tx.Query(ctx, `select r.rolname::text, u.rolname::text, m.admin_option, m.inherit_option, m.set_option
				from pg_auth_members m join pg_roles r on r.oid = m.roleid join pg_roles u on u.oid = m.member
				where r.rolname = $1 and u.rolname = $2`, edge.Role, edge.Member)
			if err != nil {
				return err
			}
			existing, err := pgx.CollectRows(rows, pgx.RowToStructByPos[templateMembership])
			if err != nil {
				return err
			}
			if len(existing) != 0 {
				if slices.ContainsFunc(existing, func(got templateMembership) bool { return got != edge }) {
					return fmt.Errorf("unsupported seeded template: existing membership %q to %q has different options", edge.Role, edge.Member)
				}
				continue
			}
			if !created[edge.Role] || !created[edge.Member] {
				return fmt.Errorf("unsupported seeded template: adding required membership %q to %q would change an existing role's authority", edge.Role, edge.Member)
			}
			statement := fmt.Sprintf("grant %s to %s with admin %t, inherit %t, set %t", pgx.Identifier{edge.Role}.Sanitize(), pgx.Identifier{edge.Member}.Sanitize(), edge.Admin, edge.Inherit, edge.Set)
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `select r.rolname::text, u.rolname::text, m.admin_option, m.inherit_option, m.set_option
			from pg_auth_members m join pg_roles r on r.oid = m.roleid join pg_roles u on u.oid = m.member
			where r.rolname = any($1::text[]) or u.rolname = any($1::text[])`, written.Roles)
		if err != nil {
			return err
		}
		actual, err := pgx.CollectRows(rows, pgx.RowToStructByPos[templateMembership])
		if err != nil {
			return err
		}
		for _, edge := range actual {
			if !slices.Contains(written.Memberships, edge) {
				return fmt.Errorf("unsupported seeded template: existing membership %q to %q adds authority outside the required membership graph", edge.Role, edge.Member)
			}
		}
		var defaults bool
		if err := tx.QueryRow(ctx, `select exists (select from pg_db_role_setting s join pg_roles r on r.oid = s.setrole
			where r.rolname = any($1::text[]) and cardinality(s.setconfig) > 0)`, written.Roles).Scan(&defaults); err != nil {
			return err
		}
		if defaults {
			return fmt.Errorf("unsupported seeded template: an existing dependency role has defaults outside the required database/login settings")
		}
		return nil
	})
}

var seededTemplateSettings = struct {
	sync.Mutex
	byDatabase map[string][]templateSetting
}{byDatabase: map[string][]templateSetting{}}

func rememberTemplateSettings(database string, settings []templateSetting) {
	seededTemplateSettings.Lock()
	seededTemplateSettings.byDatabase[database] = slices.Clone(settings)
	seededTemplateSettings.Unlock()
}

func rememberSeededTemplateRoleSettings(t *testing.T, store *Store) {
	t.Helper()
	rows, err := store.Pool.Query(t.Context(), `select s.setrole <> 0, split_part(x.setting, '=', 1),
		substring(x.setting from position('=' in x.setting) + 1)
		from pg_db_role_setting s cross join lateral unnest(s.setconfig) x(setting)
		where s.setdatabase = (select oid from pg_database where datname = current_database())
		and s.setrole in (0, (select oid from pg_roles where rolname = current_user))
		order by s.setrole, x.setting`)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := pgx.CollectRows(rows, pgx.RowToStructByPos[templateSetting])
	if err != nil {
		t.Fatal(err)
	}
	rememberTemplateSettings(store.Pool.Config().ConnConfig.Database, settings)
}

func copySeededTemplateRoleSettings(t *testing.T, admin url.URL, template, destination string) {
	t.Helper()
	seededTemplateSettings.Lock()
	settings := seededTemplateSettings.byDatabase[template]
	seededTemplateSettings.Unlock()
	if len(settings) == 0 {
		return
	}
	conn, err := pgx.Connect(t.Context(), admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if err := applyTemplateSettings(t.Context(), conn, destination, settings); err != nil {
		t.Fatalf("copy the seeded template's database-specific defaults: %v", err)
	}
	rememberTemplateSettings(destination, settings)
}

func applyTemplateSettings(ctx context.Context, conn *pgx.Conn, database string, settings []templateSetting) error {
	if len(settings) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for _, setting := range settings {
			target := "alter database " + pgx.Identifier{database}.Sanitize()
			if setting.Login {
				target = "alter role current_user in database " + pgx.Identifier{database}.Sanitize()
			}
			literal := "E'" + strings.ReplaceAll(strings.ReplaceAll(setting.Value, "\\", "\\\\"), "'", "''") + "'"
			if _, err := tx.Exec(ctx, target+" set "+pgx.Identifier{setting.Name}.Sanitize()+" to "+literal); err != nil {
				return fmt.Errorf("restore database-specific setting %q: %w", setting.Name, err)
			}
			var got string
			if err := tx.QueryRow(ctx, `select split_part(x.setting, '=', 1) || '=' || substring(x.setting from position('=' in x.setting) + 1)
				from pg_db_role_setting s cross join lateral unnest(s.setconfig) x(setting)
				where s.setdatabase = (select oid from pg_database where datname = $1)
				and s.setrole = case when $2 then (select oid from pg_roles where rolname = current_user) else 0 end
				and split_part(x.setting, '=', 1) = $3`, database, setting.Login, setting.Name).Scan(&got); err != nil {
				return err
			}
			if got != setting.Name+"="+setting.Value {
				return fmt.Errorf("unsupported seeded template: database-specific setting %q does not round-trip without changing its semantics", setting.Name)
			}
		}
		return nil
	})
}

func readSeededTemplateMade(t *testing.T, dump string) seededTemplateMade {
	t.Helper()
	text, err := os.ReadFile(strings.TrimSuffix(dump, ".dump") + ".keys")
	if err != nil {
		t.Fatalf("read the made keys beside %s: %v", dump, err)
	}
	var written seededTemplateMade
	if err := json.Unmarshal(text, &written); err != nil {
		t.Fatalf("read the made keys beside %s: %v", dump, err)
	}
	return written
}

func testRolePolicyTemplateRestore(t *testing.T) {
	dump := runfilesPath(t, rolePolicySeededTemplate)
	if dump == "" {
		testdb.SkipOutsideCI(t, "%s is unset: the restore part needs the real writer's role/policy fixture dump", rolePolicySeededTemplate)
	}
	ctx := t.Context()
	admin := adminDatabaseURL(t)
	written := readSeededTemplateMade(t, dump)
	wantRoles := []string{templateExistingRole, templateMemberRole, templateReaderRole}
	wantMemberships := []templateMembership{{Role: templateMemberRole, Member: templateReaderRole, Inherit: true}}
	if !slices.Equal(written.Roles, wantRoles) || !slices.Equal(written.Memberships, wantMemberships) {
		t.Fatalf("the role/policy writer recorded roles %q and memberships %+v, want %q and %+v", written.Roles, written.Memberships, wantRoles, wantMemberships)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := ensureTemplateRoles(canceled, url.URL{}, seededTemplateMade{}); err != nil {
		t.Fatalf("a manifest without roles needs no destination connection: %v", err)
	}
	conn, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	for _, role := range []string{templateReaderRole, templateMemberRole, templateUnrelatedRole} {
		var exists bool
		if err := conn.QueryRow(ctx, "select exists (select from pg_roles where rolname = $1)", role).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Fatalf("the writer's private-cluster role %q already exists before any fixture restore; the missing-role control needs a fresh target service", role)
		}
	}
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 0))", templateRolesLock); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, "select exists (select from pg_roles where rolname = $1)", templateExistingRole).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return nil
		}
		_, err := tx.Exec(ctx, "create role "+pgx.Identifier{templateExistingRole}.Sanitize()+" login connection limit 7 password 'existing-fixture-not-a-secret'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	existingBefore := templateRoleState(t, conn, templateExistingRole)
	missing := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
	if err := restoreDumpError(t, missing, dump); err == nil || !strings.Contains(err.Error(), `role "`+templateReaderRole+`" does not exist`) {
		t.Fatalf("the actual writer's dump restored without its policy role, or failed for another reason: %v", err)
	} else {
		t.Logf("missing-role-before control: %v", err)
	}
	set := rolePolicyTemplateSet()
	digest := migrationSetDigest(t, set)
	var restored [2]databaseFacts
	t.Run("concurrent destination restores", func(t *testing.T) {
		for i := range restored {
			t.Run(fmt.Sprintf("restore %d", i+1), func(t *testing.T) {
				t.Parallel()
				store := openEmptyTestStore(t)
				made, _, _ := restoreSeededTemplate(t, admin, store.Pool.Config().ConnConfig.Database, digest, dump)
				restored[i] = factsOf(t, store, made)
				requireTemplatePolicySemantics(t, store)
				requireTemplateDatabaseDefaults(t, store)
			})
		}
	})
	if t.Failed() {
		return
	}
	if after := templateRoleState(t, conn, templateExistingRole); after != existingBefore {
		t.Error("restoring the fixture changed an existing destination role's attributes, credential, settings or memberships")
	}
	var safe bool
	if err := conn.QueryRow(ctx, `select not rolcanlogin and not rolsuper and not rolcreatedb
		and not rolcreaterole and not rolreplication and not rolbypassrls and rolinherit
		and rolconnlimit = -1 and rolpassword is null and rolvaliduntil is null
		from pg_authid where rolname = $1`, templateReaderRole).Scan(&safe); err != nil {
		t.Fatal(err)
	}
	if !safe {
		t.Error("the restored reader is not a credential-free unprivileged NOLOGIN placeholder")
	}
	var unrelatedExists bool
	if err := conn.QueryRow(ctx, "select exists (select from pg_roles where rolname = $1)", templateUnrelatedRole).Scan(&unrelatedExists); err != nil {
		t.Fatal(err)
	}
	if unrelatedExists {
		t.Error("restoring the fixture copied an unrelated writer-cluster role")
	}
	if err := ensureTemplateRoles(ctx, admin, written); err != nil {
		t.Fatalf("prepare the same role dependencies again: %v", err)
	}
	if after := templateRoleState(t, conn, templateExistingRole); after != existingBefore {
		t.Error("repeating role preparation changed the existing destination role")
	}
	slow := openEmptyTestStore(t)
	made, _, _ := migrateAndSeed(t, ctx, slow, set)
	want := factsOf(t, slow, made)
	for i, got := range restored {
		if diff := schemaDiff(want.schema, got.schema); diff != "" {
			t.Errorf("role/policy restore %d differs from the real migration/seed path (- migrated, + restored):\n%s", i+1, diff)
		}
		if !maps.Equal(want.rows, got.rows) {
			t.Errorf("role/policy restore %d has row counts %v, want %v", i+1, got.rows, want.rows)
		}
		if !slices.Equal(want.keys, got.keys) {
			t.Errorf("role/policy restore %d has made keys %v, want %v", i+1, got.keys, want.keys)
		}
	}
	t.Run("unsupported role semantics", testUnsupportedTemplateRoles)
}

func templateRoleState(t *testing.T, q pgmigrate.Querier, role string) string {
	t.Helper()
	var state string
	if err := q.QueryRow(t.Context(), `select jsonb_build_object('role', to_jsonb(r),
		'settings', coalesce((select jsonb_agg(to_jsonb(s) order by s.setdatabase, s.setrole)
			from pg_db_role_setting s where s.setrole = r.oid), '[]'::jsonb),
		'memberships', coalesce((select jsonb_agg(to_jsonb(m) order by m.oid)
			from pg_auth_members m where r.oid in (m.roleid, m.member, m.grantor)), '[]'::jsonb))::text
		from pg_authid r where r.rolname = $1`, role).Scan(&state); err != nil {
		t.Fatalf("read the destination role's state: %v", err)
	}
	return state
}

func requireTemplatePolicySemantics(t *testing.T, store *Store) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "set local session authorization "+pgx.Identifier{templateReaderRole}.Sanitize()); err != nil {
			return err
		}
		var visible []int32
		if err := tx.QueryRow(ctx, "select array_agg(k order by k) from public.t").Scan(&visible); err != nil {
			return err
		}
		if !slices.Equal(visible, []int32{10}) {
			return fmt.Errorf("the restored policy and inherited column grant expose %v, want only [10]", visible)
		}
		for _, statement := range []string{"select s from public.t", "set local role " + pgx.Identifier{templateMemberRole}.Sanitize()} {
			err := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
				_, err := savepoint.Exec(ctx, statement)
				return err
			})
			if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				return fmt.Errorf("%s was allowed or refused for another reason: %v", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("use the restored policy, inherited grant and SET FALSE membership as its role: %v", err)
	}
}

func requireTemplateDatabaseDefaults(t *testing.T, store *Store) {
	t.Helper()
	admin := adminDatabaseURL(t)
	template := store.Pool.Config().ConnConfig.Database
	store.Pool.Close()
	copy := testdb.DatabaseOn(t, admin.String(), template, "dispatch_test")
	parsed, err := url.Parse(copy)
	if err != nil {
		t.Fatal("the copy's URL does not parse")
	}
	copySeededTemplateRoleSettings(t, admin, template, strings.TrimPrefix(parsed.Path, "/"))
	conn, err := pgx.Connect(t.Context(), copy)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var got string
	if err := conn.QueryRow(t.Context(), "show statement_timeout").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "37s" {
		t.Errorf("a copy of the restored fixture starts statement_timeout at %s, want 37s", got)
	}
}

func testUnsupportedTemplateRoles(t *testing.T) {
	ctx := t.Context()
	suffix := randomDatabaseSuffix(t)
	role, member := "ib_template_"+suffix, "ib_template_member_"+suffix
	dropRolesAtEnd(t, role, member)
	store := openEmptyTestStore(t)
	for _, statement := range []string{
		"create role " + role + " nologin",
		"create role " + member + " nologin",
		"create table template_role_probe (c int)",
		"grant select on template_role_probe to " + role,
	} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name, setup, reset, want string
	}{
		{"login membership", "grant " + role + " to current_user", "revoke " + role + " from current_user", "reaches the migrating login"},
		{"role default", "alter role " + role + " set work_mem = '5MB'", "alter role " + role + " reset work_mem", "global or another role's database-specific default"},
		{"RLS bypass", "alter role " + role + " bypassrls", "alter role " + role + " nobypassrls", "BYPASSRLS"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := store.Pool.Exec(ctx, row.setup); err != nil {
				t.Fatal(err)
			}
			_, refused := templateRoleDependencies(ctx, store.Pool)
			if _, err := store.Pool.Exec(ctx, row.reset); err != nil {
				t.Fatal(err)
			}
			if refused == nil || !strings.Contains(refused.Error(), row.want) {
				t.Fatalf("the writer did not explicitly refuse %s: %v", row.name, refused)
			}
		})
	}
	admin := adminDatabaseURL(t)
	before := templateRoleState(t, store.Pool, member)
	written := seededTemplateMade{Roles: []string{role, member}, Memberships: []templateMembership{{Role: role, Member: member, Inherit: true, Set: true}}}
	if err := ensureTemplateRoles(ctx, admin, written); err == nil || !strings.Contains(err.Error(), "would change an existing role's authority") {
		t.Fatalf("restoring a missing membership between existing roles did not refuse: %v", err)
	}
	if after := templateRoleState(t, store.Pool, member); after != before {
		t.Error("a refused restore changed an existing role")
	}
}
