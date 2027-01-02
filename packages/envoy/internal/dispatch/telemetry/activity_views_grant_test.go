package telemetry_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const activityViewsGrantVersion = 20270102054426

var activityParameters = map[string]struct{ kind, value string }{
	"host_refs": {"Array(String)", "['box-1']"},
	"sessions":  {"Array(String)", "['ses-a']"},
	"children":  {"Bool", "true"},
	"since":     {"DateTime64(3, 'UTC')", "'2026-12-26 00:00:00.000'"},
	"until":     {"DateTime64(3, 'UTC')", "'2026-12-27 00:00:00.000'"},
}

type activityView struct {
	name, parameters, columns string
}

var activityViews = []activityView{
	{"events.activity_loads_public", "host_refs",
		"host_ref String, batch Int32, loaded_at DateTime64(3, 'UTC'), load_block Int64, parts UInt32, reset_sessions UInt32"},
	{"events.activity_load_starts_public", "host_refs",
		"host_ref String, batch Int32, started_at DateTime64(3, 'UTC')"},
	{"events.activity_host_invalidations_public", "host_refs",
		"host_ref String, at DateTime64(3, 'UTC'), inval_block Int64"},
	{"events.activity_sessions_public", "host_refs sessions children",
		"host_ref String, session_id String, batch Int32, title Nullable(String), role Nullable(String), " +
			"parent_session Nullable(String), started_at Nullable(DateTime64(3, 'UTC')), ended_at Nullable(DateTime64(3, 'UTC')), " +
			"cwd_issues Array(String), issue_keys Array(String)"},
	{"events.activity_session_batches_public", "host_refs sessions",
		"host_ref String, batch Int32, session_id String, issue_keys Array(String)"},
	{"events.activity_session_resets_public", "host_refs sessions",
		"host_ref String, batch Int32, session_id String, raw_file_hash UInt64, scope LowCardinality(Nullable(String)), issue_keys Array(String)"},
	{"events.activity_session_invalidations_public", "host_refs sessions",
		"host_ref String, session_id String, at DateTime64(3, 'UTC'), source LowCardinality(String), inval_block Int64, issue_keys Array(String)"},
	{"events.activity_issue_links_public", "host_refs sessions",
		"issue_key String, host_ref String, session_id String, parent_session String, depth UInt8, " +
			"found_by LowCardinality(String), worker_role LowCardinality(String), role String, " +
			"started_at DateTime64(9, 'UTC'), ended_at Nullable(DateTime64(9, 'UTC')), version UInt64, is_deleted UInt8, is_shared UInt8, " +
			"claim_periods Array(Tuple(claimed_at DateTime64(6, 'UTC'), released_at Nullable(DateTime64(6, 'UTC'))))"},
	{"events.activity_message_facts_public", "host_refs sessions since",
		"host_ref String, session_id String, seq Int64, ts Nullable(DateTime64(3, 'UTC')), role LowCardinality(String), " +
			"kind LowCardinality(String), tool_call_id Nullable(String), batch Int32, raw_file_hash UInt64, raw_line Int64, " +
			"result_kind LowCardinality(Nullable(String)), list_digest String, background_job Nullable(String), relaunch UInt8, " +
			"issue_keys Array(String)"},
	{"events.activity_tool_calls_public", "host_refs sessions since until",
		"host_ref String, session_id String, call_id String, tool LowCardinality(Nullable(String)), class LowCardinality(String), " +
			"started_at Nullable(DateTime64(3, 'UTC')), ended_at Nullable(DateTime64(3, 'UTC')), duration_s Nullable(Float64), " +
			"is_error Nullable(Bool), exit_code Nullable(Int32), is_async Nullable(Bool), rev Int64, batch Int32, " +
			"raw_file_hash UInt64, result_line Nullable(Int64), skill_candidate UInt8, " +
			"skill_reader LowCardinality(String), skill_setup UInt8, skill_operands UInt32, " +
			"skill_loads Array(Tuple(name String, method LowCardinality(String), partial UInt8)), " +
			"skill_splits Array(Tuple(digest String, operands UInt32, loads Array(Tuple(name String, method LowCardinality(String), partial UInt8)))), " +
			"issue_keys Array(String)"},
	{"events.activity_skill_offers_public", "host_refs sessions",
		"host_ref String, session_id String, entry_id String, block_index Int32, ts Nullable(DateTime64(3, 'UTC')), " +
			"kind LowCardinality(String), batch Int32, raw_file_hash UInt64, has_skills UInt8, offered Array(String), " +
			"offers_parsed UInt8, issue_keys Array(String)"},
	{"events.activity_state_sets_public", "host_refs sessions",
		"host_ref String, session_id String, outcome LowCardinality(String), version UInt64, classifier LowCardinality(String), " +
			"epoch UInt32, cut_loads Int64, cut_inval Int64, " +
			"intervals Array(Tuple(state LowCardinality(String), started_at DateTime64(3, 'UTC'), ended_at DateTime64(3, 'UTC'), " +
			"clock LowCardinality(String), counted UInt8, wait_kind LowCardinality(String), " +
			"wait_targets Array(Tuple(kind LowCardinality(String), call_id String)))), " +
			"facts Array(Tuple(kind LowCardinality(String), class LowCardinality(String), started_at DateTime64(3, 'UTC'), " +
			"ended_at DateTime64(3, 'UTC'))), has_error UInt8, issue_keys Array(String)"},
	{"events.activity_interval_cuts_public", "",
		"taken_at DateTime64(3, 'UTC'), cut_loads Int64, cut_inval Int64"},
	{"events.activity_interval_epochs_public", "",
		"epoch UInt32, at DateTime64(3, 'UTC')"},
}

var activityUnnamed = activityView{"events.activity_transcript_entries_public", "host_refs sessions",
	"host_ref String, session_id String, seq Int64, text String"}

var activityLegionViews = []string{"events.stage_visits_public", "events.issue_pull_requests_public"}

func (view activityView) standIn() string {
	var columns []string
	depth, start := 0, 0
	for i, r := range view.columns {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				columns = append(columns, view.columns[start:i])
				start = i + 1
			}
		}
	}
	columns = append(columns, view.columns[start:])
	selected := make([]string, 0, len(columns))
	for _, column := range columns {
		name, kind, _ := strings.Cut(strings.TrimSpace(column), " ")
		selected = append(selected, "defaultValueOfTypeName('"+strings.ReplaceAll(kind, "'", `\'`)+"') AS `"+name+"`")
	}
	statement := "CREATE OR REPLACE VIEW " + view.name + " (" + view.columns + ")\n" +
		"DEFINER = CURRENT_USER SQL SECURITY DEFINER AS\nSELECT " + strings.Join(selected, ", ")
	var conditions []string
	for _, parameter := range strings.Fields(view.parameters) {
		conditions = append(conditions, "isNotNull({"+parameter+":"+activityParameters[parameter].kind+"})")
	}
	if len(conditions) > 0 {
		statement += "\nWHERE " + strings.Join(conditions, " AND ")
	}
	return statement
}

func (view activityView) read() string {
	var arguments []string
	for _, parameter := range strings.Fields(view.parameters) {
		arguments = append(arguments, parameter+" = "+activityParameters[parameter].value)
	}
	if len(arguments) == 0 {
		return "SELECT * FROM " + view.name
	}
	return "SELECT * FROM " + view.name + "(" + strings.Join(arguments, ", ") + ")"
}

// TestLegionDispatchReaderReadsTheActivityViewsAloneOnceGranted holds the activity views' grant
// migration to what it does, on a store that records every earlier migration of the schema folder
// and applies that migration alone. The views are stand-ins of the test's own: each carries its
// store view's name, parameters and declared columns, and answers one row of each column's default
// value. A fifteenth view of the same kind, named as the store's transcript entries view, is one the
// migration does not name. Before the migration, legion_dispatch, legion_read and a user of each role
// are refused each of the fourteen views (ClickHouse's exception 497, ACCESS_DENIED): the control.
// The admin login must read one row of each view, else the test reads UNKNOWN. The migration applies
// while none of the views exists. Once they are made again, legion_dispatch and a user that holds
// only legion_dispatch_reader read every column of each of the fourteen, the same row the admin login
// reads; a user of every other role reads none of them, and legion_dispatch is still refused the
// fifteenth view. Before the migration, system.grants must hold legion_dispatch_reader's SELECT on
// events.stage_visits_public and events.issue_pull_requests_public, which an earlier migration grants.
// Every row of ClickHouse's access tables (system.grants, role_grants, roles, users,
// settings_profile_elements, settings_profiles, row_policies, quotas and quota_limits) is read before
// and after the migration. No row may be removed. Each added row must be a system.grants row of
// legion_dispatch_reader, SELECT on one of the fourteen views in events, with no column, no partial
// revoke and no grant option, and the added rows must name each of the fourteen once. Each must be
// needed: with that row alone revoked, legion_dispatch is refused its view; with each granted back,
// the access tables are as they were. Before the migration, each reader login must hold a row of
// system.role_grants, and legion_reader, legion_dispatch_reader and every role either login has
// enabled must each have a row of system.grants and of system.settings_profile_elements, else the
// test reads UNKNOWN. The definition of every table, view and dictionary outside the system
// databases, beside the fifteen views the test makes, is read from system.tables before and after,
// and none may change. legion_dispatch can neither insert into, change the comment or query of,
// nor drop any of the fourteen views, nor grant one on. The migration's statements run again add
// the same rows as the first run and change no definition; and legion_dispatch and the user of its
// role still read the fourteen views made again in place.
//
//nolint:paralleltest // sharedStore.Start leases one shared event store and refuses concurrent tests.
func TestLegionDispatchReaderReadsTheActivityViewsAloneOnceGranted(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	ctx := t.Context()
	schema := store.Client(telemetrytest.Schema)
	applied, err := telemetrytest.MigrateBefore(ctx, schema, activityViewsGrantVersion)
	if err != nil {
		t.Fatalf("apply the migrations before %d: %v", activityViewsGrantVersion, err)
	}
	t.Logf("the store took %d migrations before %d at the test's start, none where its prepared state holds them all: %v", len(applied), activityViewsGrantVersion, applied)
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		t.Fatal(err)
	}
	var earlier []string
	var migrationSQL string
	for _, migration := range migrations {
		if migration.Version < activityViewsGrantVersion {
			earlier = append(earlier, strconv.Itoa(migration.Version))
		}
		if migration.Version == activityViewsGrantVersion {
			migrationSQL = migration.SQL
		}
	}
	if recorded := store.Query(t, telemetrytest.Admin, "SELECT version FROM events.legion_schema_versions FINAL ORDER BY version"); recorded != strings.Join(earlier, "\n") {
		t.Fatalf("the store before the grant records the migrations %q, want those of the schema folder before %d and no other: %q", strings.Split(recorded, "\n"), activityViewsGrantVersion, earlier)
	}
	store.GrantReaders(t)
	admin := store.Client(telemetrytest.Admin)
	exec := func(client *telemetry.Client, statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if err := client.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	answer := func(login telemetry.Login, statement string) (string, error) {
		answer, err := store.Client(login).Query(ctx, statement+" FORMAT TabSeparated")
		return strings.TrimSuffix(answer, "\n"), err
	}
	refusedOn := func(err error, view string) bool {
		return telemetry.IsCode(err, accessDenied) && strings.Contains(err.Error(), " ON "+view)
	}
	made := append(slices.Clone(activityViews), activityUnnamed)
	var standIns, drops, madeNames []string
	for _, view := range made {
		standIns = append(standIns, view.standIn())
		drops = append(drops, "DROP VIEW "+view.name)
		madeNames = append(madeNames, "'"+strings.TrimPrefix(view.name, "events.")+"'")
	}
	adminRows := map[string]string{}
	adminReads := func(when string) {
		t.Helper()
		for _, view := range made {
			got, err := answer(telemetrytest.Admin, view.read())
			if err != nil || got == "" || strings.Contains(got, "\n") {
				t.Fatalf("UNKNOWN: %s the admin login reads %s as %q (%v), want one row, so a read the grant allows or refuses could not be seen", when, view.name, got, err)
			}
			if want, ok := adminRows[view.name]; ok && got != want {
				t.Fatalf("%s the admin login reads %s as %q, want %q, the row it read before", when, view.name, got, want)
			}
			adminRows[view.name] = got
		}
	}
	viewState := func(login telemetry.Login, view activityView) string {
		t.Helper()
		got, err := answer(login, view.read())
		switch {
		case err == nil && got == adminRows[view.name]:
			return "reads"
		case err == nil:
			t.Errorf("%s reads %s as %q, want the admin login's %q or ACCESS_DENIED", login.User, view.name, got, adminRows[view.name])
			return "misreads"
		case refusedOn(err, view.name):
			return "refused"
		default:
			t.Errorf("%s reading %s fails otherwise than ACCESS_DENIED on it: %v", login.User, view.name, err)
			return "fails"
		}
	}
	viewStates := func(login telemetry.Login) string {
		t.Helper()
		states := make([]string, 0, len(activityViews))
		for _, view := range activityViews {
			states = append(states, viewState(login, view))
		}
		return strings.Join(states, " ")
	}
	every := func(state string) string {
		return strings.TrimSuffix(strings.Repeat(state+" ", len(activityViews)), " ")
	}
	readsAll, refusedAll := every("reads"), every("refused")
	unnamedRefused := func(when string) {
		t.Helper()
		if got := viewState(telemetrytest.DispatchReader, activityUnnamed); got != "refused" {
			t.Errorf("%s legion_dispatch reading %s, which the migration does not name, %s it, want ACCESS_DENIED", when, activityUnnamed.name, got)
		}
	}
	identifier := func(name string) string {
		return "`" + strings.NewReplacer(`\`, `\\`, "`", "\\`").Replace(name) + "`"
	}
	unescape := strings.NewReplacer(`\\`, `\`, `\'`, `'`, `\t`, "\t", `\n`, "\n", `\r`, "\r", `\b`, "\b", `\f`, "\f", `\0`, "\x00")
	probes := map[string]telemetry.Login{}
	t.Cleanup(func() {
		for _, login := range probes {
			if err := admin.Exec(context.Background(), "DROP USER IF EXISTS "+identifier(login.User)); err != nil {
				t.Errorf("drop %s: %v", login.User, err)
			}
		}
	})
	probe := func(role string) telemetry.Login {
		t.Helper()
		if login, ok := probes[role]; ok {
			return login
		}
		login := telemetry.Login{User: "activity_probe_" + role, Password: "probe"}
		exec(admin, "CREATE USER "+identifier(login.User)+" IDENTIFIED WITH sha256_password BY '"+login.Password+"'")
		probes[role] = login
		exec(admin, "GRANT "+identifier(role)+" TO "+identifier(login.User))
		return login
	}
	rolesRead := func(when, reader string) {
		t.Helper()
		roles := strings.Split(store.Query(t, telemetrytest.Admin, "SELECT name FROM system.roles ORDER BY name"), "\n")
		for i, role := range roles {
			roles[i] = unescape.Replace(role)
		}
		for _, role := range []string{telemetry.RoleReader, telemetry.RoleDispatchReader, telemetry.RoleBusWriter} {
			if !slices.Contains(roles, role) {
				t.Fatalf("UNKNOWN: system.roles lists %q, without %s, so a user of each role cannot be probed", roles, role)
			}
		}
		for _, role := range roles {
			want := refusedAll
			if role == reader {
				want = readsAll
			}
			if got := viewStates(probe(role)); got != want {
				t.Errorf("%s a user that holds only %s reads the fourteen views as %q, want %q", when, role, got, want)
			}
		}
	}
	enabledRoles := func(login telemetry.Login) []string {
		t.Helper()
		got, err := answer(login, "SELECT role_name FROM system.enabled_roles ORDER BY role_name")
		if err != nil || got == "" {
			t.Fatalf("UNKNOWN: %s reads its enabled roles, its default roles, in system.enabled_roles as %q (%v)", login.User, got, err)
		}
		return strings.Split(got, "\n")
	}
	type rowsRead struct {
		login        telemetry.Login
		fields, from string
	}
	rows := func(reads []rowsRead) []string {
		t.Helper()
		var rows []string
		for _, read := range reads {
			if answer := store.Query(t, read.login, "SELECT "+read.fields+", * FROM "+read.from); answer != "" {
				rows = append(rows, strings.Split(answer, "\n")...)
			}
		}
		slices.Sort(rows)
		return rows
	}
	var accessReads []rowsRead
	for _, table := range []string{
		"system.grants", "system.role_grants", "system.roles", "system.users", "system.settings_profile_elements",
		"system.settings_profiles", "system.row_policies", "system.quotas", "system.quota_limits",
	} {
		accessReads = append(accessReads, rowsRead{telemetrytest.Admin, "'" + table + "'", table})
	}
	viewsHeld := func() string {
		t.Helper()
		return store.Query(t, telemetrytest.Admin, "SELECT count() FROM system.tables WHERE database = 'events' AND name IN ("+strings.Join(madeNames, ", ")+")")
	}
	definitionReads := []rowsRead{{telemetrytest.Admin, "'system.tables'", "(SELECT database, name, create_table_query FROM system.tables WHERE database NOT IN ('system', 'INFORMATION_SCHEMA', 'information_schema') AND NOT (database = 'events' AND name IN (" + strings.Join(madeNames, ", ") + ")))"}}
	difference := func(before, after []string) (added, removed []string) {
		left := map[string]int{}
		for _, row := range before {
			left[row]++
		}
		for _, row := range after {
			if left[row] > 0 {
				left[row]--
			} else {
				added = append(added, row)
			}
		}
		for _, row := range before {
			if left[row] > 0 {
				left[row]--
				removed = append(removed, row)
			}
		}
		return added, removed
	}
	const definitionsRead = "the definitions in system.tables, beside the fifteen views the test makes,"
	unchanged := func(when string, before []string) {
		t.Helper()
		if more, less := difference(before, rows(definitionReads)); len(more) > 0 || len(less) > 0 {
			t.Errorf("%s %s hold the rows %q more and %q less than before the grant, want none", when, definitionsRead, more, less)
		}
	}
	statements, err := telemetry.Statements(migrationSQL)
	if err != nil || len(statements) == 0 {
		t.Fatalf("migration %d of the embedded schema splits into %d statements (%v)", activityViewsGrantVersion, len(statements), err)
	}
	logins := []telemetry.Login{telemetrytest.DispatchReader, telemetrytest.Reader}

	exec(admin, standIns...)
	adminReads("before the grant")
	if got := viewStates(telemetrytest.DispatchReader); got != refusedAll {
		t.Errorf("control: before the grant legion_dispatch reads the fourteen views as %q, want %q, so the check cannot fail", got, refusedAll)
	}
	if got := viewStates(telemetrytest.Reader); got != refusedAll {
		t.Errorf("before the grant legion_read reads the fourteen views as %q, want %q", got, refusedAll)
	}
	unnamedRefused("before the grant")
	rolesRead("control: before the grant", "")
	accessBefore := rows(accessReads)
	definitionsBefore := rows(definitionReads)
	if len(definitionsBefore) == 0 {
		t.Fatalf("UNKNOWN: system.tables lists no table, view or dictionary outside the system databases, so a changed definition could not be seen")
	}
	heldBefore := func(table string, field int, name string) bool {
		return slices.ContainsFunc(accessBefore, func(row string) bool {
			fields := strings.Split(row, "\t")
			return fields[0] == table && len(fields) > field && fields[field] == name
		})
	}
	for _, view := range activityLegionViews {
		if !slices.ContainsFunc(accessBefore, func(row string) bool {
			grant := strings.Split(row, "\t")
			return len(grant) == 11 && grant[0] == "system.grants" && unescape.Replace(grant[2]) == telemetry.RoleDispatchReader &&
				grant[3] == "SELECT" && grant[5] == "events" && "events."+unescape.Replace(grant[6]) == view && grant[7] == `\N` && grant[8] == "0"
		}) {
			t.Errorf("before the grant system.grants holds no SELECT of %s on %s, which an earlier migration grants it", telemetry.RoleDispatchReader, view)
		}
	}
	readerRoles := []string{telemetry.RoleReader, telemetry.RoleDispatchReader}
	for _, login := range logins {
		if !heldBefore("system.role_grants", 1, login.User) {
			t.Fatalf("UNKNOWN: system.role_grants holds no row of %s, so a role given to it or taken from it could not be seen", login.User)
		}
		for _, role := range enabledRoles(login) {
			if !slices.Contains(readerRoles, role) {
				readerRoles = append(readerRoles, role)
			}
		}
	}
	for _, role := range readerRoles {
		for _, read := range []struct {
			table string
			field int
		}{{"system.grants", 2}, {"system.settings_profile_elements", 3}} {
			if !heldBefore(read.table, read.field, role) {
				t.Fatalf("UNKNOWN: %s holds no row of %s, a reader login's role, so a change to that role could not be seen", read.table, role)
			}
		}
	}

	exec(admin, drops...)
	if views := viewsHeld(); views != "0" {
		t.Fatalf("the store holds %s of the fifteen views before the grant applies, want none", views)
	}
	applied, err = telemetrytest.MigrateBefore(ctx, schema, activityViewsGrantVersion+1)
	if err != nil || !slices.Equal(applied, []int{activityViewsGrantVersion}) {
		t.Fatalf("the grant's run applied %v (%v), want %d alone", applied, err, activityViewsGrantVersion)
	}
	if views := viewsHeld(); views != "0" {
		t.Errorf("the store holds %s of the fifteen views once the grant applied, want none: the grant must apply before the store makes them", views)
	}
	exec(admin, standIns...)
	adminReads("after the grant")

	accessChange := func(when string) []string {
		t.Helper()
		added, removed := difference(accessBefore, rows(accessReads))
		if len(added) == 0 || len(removed) > 0 {
			t.Errorf("%s the access tables hold the rows %q more and %q less than before the grant, want some more and none less", when, added, removed)
		}
		return added
	}
	added := accessChange("after the grant")
	unchanged("after the grant", definitionsBefore)
	var grantedViews []string
	for _, row := range added {
		grant := strings.Split(row, "\t")
		if len(grant) != 11 || grant[0] != "system.grants" || grant[1] != `\N` || unescape.Replace(grant[2]) != telemetry.RoleDispatchReader ||
			grant[3] != "SELECT" || grant[4] != "" || grant[5] != "events" || grant[7] != `\N` || grant[8] != "0" || grant[9] != "0" || grant[10] != "0" {
			t.Errorf("after the grant the access tables hold the added row %q, want each added row a system.grants row of %s, SELECT on one view in events, with no column, no partial revoke, no grant option and no wildcard", row, telemetry.RoleDispatchReader)
			continue
		}
		view := "events." + unescape.Replace(grant[6])
		index := slices.IndexFunc(activityViews, func(v activityView) bool { return v.name == view })
		if index < 0 {
			t.Errorf("after the grant the access tables hold the added row %q, on %s, which is none of the fourteen views", row, view)
			continue
		}
		grantedViews = append(grantedViews, view)
		on := "SELECT ON " + identifier("events") + "." + identifier(unescape.Replace(grant[6]))
		role := identifier(telemetry.RoleDispatchReader)
		exec(admin, "REVOKE "+on+" FROM "+role)
		without := viewState(telemetrytest.DispatchReader, activityViews[index])
		exec(admin, "GRANT "+on+" TO "+role)
		if without != "refused" {
			t.Errorf("after the grant, with the added row %q alone revoked, legion_dispatch %s %s, want ACCESS_DENIED: each added row must be needed", row, without, view)
		}
	}
	if more, less := difference(accessBefore, rows(accessReads)); !slices.Equal(more, added) || len(less) > 0 {
		t.Fatalf("after each added row was revoked and granted back, the access tables hold the rows %q more and %q less than before the grant, want %q more and none less", more, less, added)
	}
	slices.Sort(grantedViews)
	var wantViews []string
	for _, view := range activityViews {
		wantViews = append(wantViews, view.name)
	}
	slices.Sort(wantViews)
	if !slices.Equal(grantedViews, wantViews) {
		t.Errorf("after the grant the added rows grant SELECT on %q, want each of the fourteen views once: %q", grantedViews, wantViews)
	}
	rolesRead("after the grant", telemetry.RoleDispatchReader)
	if got := viewStates(telemetrytest.DispatchReader); got != readsAll {
		t.Errorf("after the grant legion_dispatch reads the fourteen views as %q, want %q", got, readsAll)
	}
	if got := viewStates(telemetrytest.Reader); got != refusedAll {
		t.Errorf("after the grant legion_read reads the fourteen views as %q, want %q", got, refusedAll)
	}
	unnamedRefused("after the grant")
	for _, view := range activityViews {
		for _, statement := range []string{
			"INSERT INTO " + view.name + " VALUES ('probe')",
			"ALTER TABLE " + view.name + " MODIFY COMMENT 'probe'",
			"ALTER TABLE " + view.name + " MODIFY QUERY SELECT 1",
			"DROP VIEW " + view.name,
		} {
			if err := store.Client(telemetrytest.DispatchReader).Exec(ctx, statement); !refusedOn(err, view.name) {
				t.Errorf("legion_dispatch running %q: %v, want ACCESS_DENIED", statement, err)
			}
		}
		err := store.Client(telemetrytest.DispatchReader).Exec(ctx, "GRANT SELECT ON "+view.name+" TO "+identifier(telemetry.RoleReader))
		if !telemetry.IsCode(err, accessDenied) || !strings.Contains(err.Error(), "without grant option") {
			t.Errorf("legion_dispatch granting %s to %s: %v, want ACCESS_DENIED for want of the grant option", view.name, telemetry.RoleReader, err)
		}
	}

	exec(schema, statements...)
	if again := accessChange("after the migration's statements ran again,"); !slices.Equal(again, added) {
		t.Errorf("after the migration's statements ran again, the access tables hold the rows %q more than before the grant, want %q, the rows the first run added", again, added)
	}
	unchanged("after the migration's statements ran again,", definitionsBefore)
	exec(admin, standIns...)
	for _, login := range []telemetry.Login{telemetrytest.DispatchReader, probe(telemetry.RoleDispatchReader)} {
		if got := viewStates(login); got != readsAll {
			t.Errorf("after each view was made again in place, %s reads the fourteen views as %q, want %q", login.User, got, readsAll)
		}
	}
}
