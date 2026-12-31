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

const (
	experimentViewsGrantVersion = 20261227130620
	experimentTiesView          = "events.experiment_session_ties_public"
	experimentHoursView         = "events.experiment_session_hours_public"
	experimentCallsView         = "events.experiment_session_calls_public"
	experimentArguments         = "(issues = ['EXP-1', 'PRIV-1'], since = '2026-12-26 00:00:00.000', until = '2026-12-27 00:00:00.000', first_id = '', end_id = '')"
)

var experimentData = []string{
	`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, project_key, payload, issued_at, written_at) VALUES
    (1, 'project.created', 'EXP', '', 'EXP', '{"visibility":"public"}', '2026-12-26 09:00:00.000', '2026-12-26 09:00:00.000'),
    (2, 'project.created', 'PRIV', '', 'PRIV', '{"visibility":"private"}', '2026-12-26 09:00:00.000', '2026-12-26 09:00:00.000'),
    (3, 'issue.created', 'EXP', 'EXP-1', 'EXP', '{"key":"EXP-1","status":"todo","labels":[]}', '2026-12-26 09:30:00.000', '2026-12-26 09:30:00.000'),
    (4, 'issue.created', 'PRIV', 'PRIV-1', 'PRIV', '{"key":"PRIV-1","status":"todo","labels":[]}', '2026-12-26 09:30:00.000', '2026-12-26 09:30:00.000')`,
	`INSERT INTO events.dispatch_events_history (event_id, type, project, issue_key, project_key, payload, issued_at, written_at) VALUES
    (5, 'project.access_changed', 'EXP', '', 'EXP', '{"visibility":"public"}', '2026-12-26 09:45:00.000', '2026-12-26 09:45:00.000'),
    (6, 'project.access_changed', 'PRIV', '', 'PRIV', '{"visibility":"private"}', '2026-12-26 09:45:00.000', '2026-12-26 09:45:00.000')`,
	`INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories, written_at) VALUES
    ('EXP', 'public', 5, 1, ['owner/exp'], '2026-12-26 10:00:00.000'),
    ('PRIV', 'private', 6, 1, ['owner/priv'], '2026-12-26 10:00:00.000')`,
}

var experimentStandIns = []string{
	`CREATE OR REPLACE VIEW events.experiment_session_ties_public (
    issue_key String,
    host String,
    session_id String,
    worker_role String,
    found_by String,
    started_at DateTime64(3, 'UTC'),
    ended_at Nullable(DateTime64(3, 'UTC')),
    version UInt64,
    periods Array(Tuple(from_ms Int64, to_ms Int64))
)
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    issue_key,
    'box-1' AS host,
    'ses-a' AS session_id,
    'architect' AS worker_role,
    'claim' AS found_by,
    toDateTime64('2026-12-26 10:00:00', 3, 'UTC') AS started_at,
    CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS ended_at,
    toUInt64(7) AS version,
    [(toInt64(1), toInt64(2))] AS periods
FROM (SELECT arrayJoin(['EXP-1', 'PRIV-1']) AS issue_key)
WHERE has({issues:Array(String)}, issue_key)
    AND extract(issue_key, '^[^-]+') IN (SELECT project_key FROM events.public_projects)
    AND {since:DateTime64(3, 'UTC')} < {until:DateTime64(3, 'UTC')}
    AND {first_id:String} = ''
    AND {end_id:String} = ''`,
	`CREATE OR REPLACE VIEW events.experiment_session_hours_public (
    host String,
    session_id String,
    hour_utc DateTime('UTC'),
    issue_key String,
    tie_version UInt64,
    open_ms UInt64,
    states Array(Tuple(state String, ms UInt64)),
    tools Array(Tuple(class String, ms UInt64, starts UInt64)),
    priced_usd Nullable(Float64),
    model_calls UInt64,
    unpriced UInt64,
    session_batch Int32,
    set_version UInt64,
    tool_version UInt64,
    usage_batch Int32,
    published_at DateTime64(6, 'UTC'),
    priced_pusd Nullable(Int64),
    pusd_overflow UInt8
)
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT
    'box-1' AS host,
    'ses-a' AS session_id,
    toDateTime('2026-12-26 10:00:00', 'UTC') AS hour_utc,
    issue_key,
    toUInt64(7) AS tie_version,
    toUInt64(3600000) AS open_ms,
    [('model', toUInt64(3600000))] AS states,
    [('bash', toUInt64(60000), toUInt64(2))] AS tools,
    CAST(NULL AS Nullable(Float64)) AS priced_usd,
    toUInt64(0) AS model_calls,
    toUInt64(0) AS unpriced,
    toInt32(1) AS session_batch,
    toUInt64(2) AS set_version,
    toUInt64(3) AS tool_version,
    toInt32(4) AS usage_batch,
    toDateTime64('2026-12-26 13:00:00', 6, 'UTC') AS published_at,
    CAST(NULL AS Nullable(Int64)) AS priced_pusd,
    toUInt8(0) AS pusd_overflow
FROM (SELECT arrayJoin(['EXP-1', 'PRIV-1']) AS issue_key)
WHERE has({issues:Array(String)}, issue_key)
    AND extract(issue_key, '^[^-]+') IN (SELECT project_key FROM events.public_projects)
    AND {since:DateTime64(3, 'UTC')} < {until:DateTime64(3, 'UTC')}
    AND {first_id:String} = ''
    AND {end_id:String} = ''`,
	`CREATE OR REPLACE VIEW events.experiment_session_calls_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT 'ses-a' AS session_id, toUInt64(5) AS calls
WHERE has({issues:Array(String)}, 'EXP-1')
    AND {since:DateTime64(3, 'UTC')} < {until:DateTime64(3, 'UTC')}
    AND {first_id:String} = ''
    AND {end_id:String} = ''`,
}

// TestLegionDispatchReaderReadsTheTwoExperimentViewsAloneOnceGranted holds the grant migration to
// what it does, on a store that records every earlier migration of the schema folder and applies
// that migration alone. Before it, legion_dispatch, legion_read and a user of each role are refused
// events.experiment_session_ties_public and events.experiment_session_hours_public (ClickHouse's
// exception 497, ACCESS_DENIED): the control. The migration applies while neither view exists.
// Once the views are made, legion_dispatch and a user that holds only legion_dispatch_reader read
// every column of both, and a user of every other role reads neither. Every row and column of
// ClickHouse's access tables (system.grants, role_grants, roles, users, settings_profile_elements,
// settings_profiles, row_policies, quotas and quota_limits), for every user, role, profile, policy
// and quota, is read before and after the migration. No row may be removed. Each added row must be
// a role's system.grants row on one table, with no partial revoke, no grant option and no
// wildcard, and each must be needed: with that row alone revoked, legion_dispatch is refused at
// least one of the two views, and with the row granted back the access tables are as before the
// revoke. The definition of every table, view and dictionary outside the system databases, beside
// the three views the test makes, is read from system.tables before and after the migration, and
// none may change. Before any read, the admin login stores, for two projects, a row of each kind
// the store's visibility rule reads and an issue of each: Dispatch's events that make project EXP
// public and PRIV private and create EXP-1 and PRIV-1; a history-load event of each project that
// states its visibility again; and a boot snapshot row of each, with one repository, so that
// events.private_repositories lists PRIV's. The stand-ins keep a row only of an issue of a
// project in events.public_projects, the rule the store's views apply, so every read gives
// EXP-1's row and none of PRIV-1. events.public_projects, events.project_visibility read with
// FINAL and without it, events.project_visibility_ranked, events.private_repositories,
// legion_dispatch's read of events.public_projects and legion_read's read of
// events.dispatch_events_public must be the same before and after the migration. Before the
// migration, each reader login must hold a row of system.role_grants; legion_reader,
// legion_dispatch_reader and every role either login has enabled must each have a row of
// system.grants and of system.settings_profile_elements; system.tables must list at least one
// definition; and the admin login's read of each view and each of the visibility reads must give
// a row. Else the test reads UNKNOWN. legion_dispatch can neither insert into, change the comment
// or query of, nor drop either view, nor grant either on. The migration's statements run again
// add the same rows as the first run, change no definition and no visibility read, and leave each
// role's user the same reads of the two views; and legion_dispatch and the user of its role still
// read the views made again in place. The views are stand-ins of the test's own: each carries its
// view's name, its five parameters and its declared columns, and answers literal rows. A third
// view of the same parameters is one the migration does not name.
//
//nolint:paralleltest // sharedStore.Start leases one shared event store and refuses concurrent tests.
func TestLegionDispatchReaderReadsTheTwoExperimentViewsAloneOnceGranted(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	ctx := t.Context()
	schema := store.Client(telemetrytest.Schema)
	applied, err := telemetrytest.MigrateBefore(ctx, schema, experimentViewsGrantVersion)
	if err != nil {
		t.Fatalf("apply the migrations before %d: %v", experimentViewsGrantVersion, err)
	}
	t.Logf("the store took %d migrations before %d at the test's start, none where its prepared state holds them all: %v", len(applied), experimentViewsGrantVersion, applied)
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		t.Fatal(err)
	}
	var earlier []string
	var migrationSQL string
	for _, migration := range migrations {
		if migration.Version < experimentViewsGrantVersion {
			earlier = append(earlier, strconv.Itoa(migration.Version))
		}
		if migration.Version == experimentViewsGrantVersion {
			migrationSQL = migration.SQL
		}
	}
	if recorded := store.Query(t, telemetrytest.Admin, "SELECT version FROM events.legion_schema_versions FINAL ORDER BY version"); recorded != strings.Join(earlier, "\n") {
		t.Fatalf("the store before the grant records the migrations %q, want those of the schema folder before %d and no other: %q", strings.Split(recorded, "\n"), experimentViewsGrantVersion, earlier)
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
	reads := []struct{ view, statement, want string }{
		{experimentTiesView, "SELECT * FROM " + experimentTiesView + experimentArguments,
			"EXP-1\tbox-1\tses-a\tarchitect\tclaim\t2026-12-26 10:00:00.000\t\\N\t7\t[(1,2)]"},
		{experimentHoursView, "SELECT * FROM " + experimentHoursView + experimentArguments,
			"box-1\tses-a\t2026-12-26 10:00:00\tEXP-1\t7\t3600000\t[('model',3600000)]\t[('bash',60000,2)]\t\\N\t0\t0\t1\t2\t3\t4\t2026-12-26 13:00:00.000000\t\\N\t0"},
		{experimentCallsView, "SELECT * FROM " + experimentCallsView + experimentArguments, "ses-a\t5"},
	}
	granted, unnamed := reads[:2], reads[2]
	adminReads := func(when string, before bool) {
		t.Helper()
		for _, read := range reads {
			got, err := answer(telemetrytest.Admin, read.statement)
			switch {
			case before && err == nil && got == "":
				t.Fatalf("UNKNOWN: %s the admin login reads no row of %s, so a row the migration shows or hides could not be seen", when, read.view)
			case err != nil || got != read.want:
				t.Fatalf("%s the admin login reads %s as %q (%v), want %q: no row of PRIV-1, the private project's issue", when, read.view, got, err, read.want)
			}
		}
	}
	viewStates := func(login telemetry.Login) string {
		t.Helper()
		var states []string
		for _, read := range granted {
			got, err := answer(login, read.statement)
			switch {
			case err == nil && got == read.want:
				states = append(states, "reads")
			case err == nil:
				t.Errorf("%s reads %s as %q, want %q, with no row of PRIV-1, the private project's issue, or ACCESS_DENIED", login.User, read.view, got, read.want)
				states = append(states, "misreads")
			case refusedOn(err, read.view):
				states = append(states, "refused")
			default:
				t.Errorf("%s reading %s fails otherwise than ACCESS_DENIED on it: %v", login.User, read.view, err)
				states = append(states, "fails")
			}
		}
		return strings.Join(states, " ")
	}
	const readsBoth, refusedBoth = "reads reads", "refused refused"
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
		login := telemetry.Login{User: "experiment_probe_" + role, Password: "probe"}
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
			want := refusedBoth
			if role == reader {
				want = readsBoth
			}
			if got := viewStates(probe(role)); got != want {
				t.Errorf("%s a user that holds only %s reads the two views as %q, want %q", when, role, got, want)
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
	var viewNames []string
	for _, read := range reads {
		viewNames = append(viewNames, "'"+strings.TrimPrefix(read.view, "events.")+"'")
	}
	viewsHeld := func() string {
		t.Helper()
		return store.Query(t, telemetrytest.Admin, "SELECT count() FROM system.tables WHERE database = 'events' AND name IN ("+strings.Join(viewNames, ", ")+")")
	}
	definitionReads := []rowsRead{{telemetrytest.Admin, "'system.tables'", "(SELECT database, name, create_table_query FROM system.tables WHERE database NOT IN ('system', 'INFORMATION_SCHEMA', 'information_schema') AND NOT (database = 'events' AND name IN (" + strings.Join(viewNames, ", ") + ")))"}}
	visibilitySources := []struct {
		login telemetry.Login
		from  string
	}{
		{telemetrytest.Admin, "events.public_projects"},
		{telemetrytest.Admin, "events.project_visibility FINAL"},
		{telemetrytest.Admin, "events.project_visibility"},
		{telemetrytest.Admin, "events.project_visibility_ranked FINAL"},
		{telemetrytest.Admin, "events.private_repositories"},
		{telemetrytest.DispatchReader, "events.public_projects"},
		{telemetrytest.Reader, "events.dispatch_events_public"},
	}
	var visibilityReads []rowsRead
	for _, source := range visibilitySources {
		visibilityReads = append(visibilityReads, rowsRead{source.login, "'" + source.login.User + "', '" + source.from + "'", source.from})
	}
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
	unchanged := func(when, what string, before []string, reads []rowsRead) {
		t.Helper()
		if more, less := difference(before, rows(reads)); len(more) > 0 || len(less) > 0 {
			t.Errorf("%s %s hold the rows %q more and %q less than before the grant, want none", when, what, more, less)
		}
	}
	const definitionsRead = "the definitions in system.tables, beside the three views the test makes,"
	const visibilityRead = "the projects' visibility rows and the readers' reads of them"
	statements, err := telemetry.Statements(migrationSQL)
	if err != nil || len(statements) == 0 {
		t.Fatalf("migration %d of the embedded schema splits into %d statements (%v)", experimentViewsGrantVersion, len(statements), err)
	}
	logins := []telemetry.Login{telemetrytest.DispatchReader, telemetrytest.Reader}

	exec(admin, experimentData...)
	exec(admin, experimentStandIns...)
	adminReads("before the grant", true)
	if got := viewStates(telemetrytest.DispatchReader); got != refusedBoth {
		t.Errorf("control: before the grant legion_dispatch reads the two views as %q, want %q, so the check cannot fail", got, refusedBoth)
	}
	if got := viewStates(telemetrytest.Reader); got != refusedBoth {
		t.Errorf("before the grant legion_read reads the two views as %q, want %q", got, refusedBoth)
	}
	rolesRead("control: before the grant", "")
	accessBefore := rows(accessReads)
	definitionsBefore := rows(definitionReads)
	if len(definitionsBefore) == 0 {
		t.Fatalf("UNKNOWN: system.tables lists no table, view or dictionary outside the system databases, so a changed definition could not be seen")
	}
	visibilityBefore := rows(visibilityReads)
	for _, read := range visibilitySources {
		if !slices.ContainsFunc(visibilityBefore, func(row string) bool { return strings.HasPrefix(row, read.login.User+"\t"+read.from+"\t") }) {
			t.Fatalf("UNKNOWN: before the grant %s reads no row of %s, so a project made public or private could not be seen", read.login.User, read.from)
		}
	}
	heldBefore := func(table string, field int, name string) bool {
		return slices.ContainsFunc(accessBefore, func(row string) bool {
			fields := strings.Split(row, "\t")
			return fields[0] == table && len(fields) > field && fields[field] == name
		})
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

	exec(admin, "DROP VIEW "+experimentCallsView, "DROP VIEW "+experimentHoursView, "DROP VIEW "+experimentTiesView)
	if views := viewsHeld(); views != "0" {
		t.Fatalf("the store holds %s of the three views before the grant applies, want none", views)
	}
	applied, err = telemetrytest.MigrateBefore(ctx, schema, experimentViewsGrantVersion+1)
	if err != nil || !slices.Equal(applied, []int{experimentViewsGrantVersion}) {
		t.Fatalf("the grant's run applied %v (%v), want %d alone", applied, err, experimentViewsGrantVersion)
	}
	if views := viewsHeld(); views != "0" {
		t.Errorf("the store holds %s of the three views once the grant applied, want none: the grant must apply before the store makes them", views)
	}
	unchanged("after the grant", visibilityRead, visibilityBefore, visibilityReads)
	exec(admin, experimentStandIns...)
	adminReads("after the grant", false)

	accessChange := func(when string) []string {
		t.Helper()
		added, removed := difference(accessBefore, rows(accessReads))
		if len(added) == 0 || len(removed) > 0 {
			t.Errorf("%s the access tables hold the rows %q more and %q less than before the grant, want some more and none less", when, added, removed)
		}
		return added
	}
	added := accessChange("after the grant")
	unchanged("after the grant", definitionsRead, definitionsBefore, definitionReads)
	for _, row := range added {
		grant := strings.Split(row, "\t")
		if len(grant) != 11 || grant[0] != "system.grants" || grant[1] != `\N` || grant[2] == `\N` || grant[4] != "" ||
			grant[5] == `\N` || grant[6] == `\N` || grant[8] != "0" || grant[9] != "0" || grant[10] != "0" {
			t.Errorf("after the grant the access tables hold the added row %q, want each added row a role's system.grants row on one table, with no partial revoke, no grant option and no wildcard", row)
			continue
		}
		privilege := grant[3]
		if grant[7] != `\N` {
			privilege += "(" + identifier(unescape.Replace(grant[7])) + ")"
		}
		on := privilege + " ON " + identifier(unescape.Replace(grant[5])) + "." + identifier(unescape.Replace(grant[6]))
		role := identifier(unescape.Replace(grant[2]))
		held := rows(accessReads)
		exec(admin, "REVOKE "+on+" FROM "+role)
		without := viewStates(telemetrytest.DispatchReader)
		exec(admin, "GRANT "+on+" TO "+role)
		if !slices.Contains(strings.Fields(without), "refused") {
			t.Errorf("after the grant, with the added row %q alone revoked, legion_dispatch reads the two views as %q, want at least one refused: each added row must be needed", row, without)
		}
		if more, less := difference(held, rows(accessReads)); len(more) > 0 || len(less) > 0 {
			t.Fatalf("after the added row %q was revoked and granted back, the access tables hold the rows %q more and %q less than before the revoke, want none", row, more, less)
		}
	}
	rolesRead("after the grant", telemetry.RoleDispatchReader)
	if got := viewStates(telemetrytest.DispatchReader); got != readsBoth {
		t.Errorf("after the grant legion_dispatch reads the two views as %q, want %q", got, readsBoth)
	}
	if got := viewStates(telemetrytest.Reader); got != refusedBoth {
		t.Errorf("after the grant legion_read reads the two views as %q, want %q", got, refusedBoth)
	}
	if _, err := answer(telemetrytest.DispatchReader, unnamed.statement); !refusedOn(err, unnamed.view) {
		t.Errorf("after the grant legion_dispatch reading %s, which the migration does not name: %v, want ACCESS_DENIED", unnamed.view, err)
	}
	for _, read := range granted {
		for _, statement := range []string{
			"INSERT INTO " + read.view + " VALUES ('probe')",
			"ALTER TABLE " + read.view + " MODIFY COMMENT 'probe'",
			"ALTER TABLE " + read.view + " MODIFY QUERY SELECT 1",
			"DROP VIEW " + read.view,
		} {
			if err := store.Client(telemetrytest.DispatchReader).Exec(ctx, statement); !refusedOn(err, read.view) {
				t.Errorf("legion_dispatch running %q: %v, want ACCESS_DENIED", statement, err)
			}
		}
		err := store.Client(telemetrytest.DispatchReader).Exec(ctx, "GRANT SELECT ON "+read.view+" TO "+identifier(telemetry.RoleReader))
		if !telemetry.IsCode(err, accessDenied) || !strings.Contains(err.Error(), "without grant option") {
			t.Errorf("legion_dispatch granting %s to %s: %v, want ACCESS_DENIED for want of the grant option", read.view, telemetry.RoleReader, err)
		}
	}

	exec(schema, statements...)
	if again := accessChange("after the migration's statements ran again,"); !slices.Equal(again, added) {
		t.Errorf("after the migration's statements ran again, the access tables hold the rows %q more than before the grant, want %q, the rows the first run added", again, added)
	}
	unchanged("after the migration's statements ran again,", definitionsRead, definitionsBefore, definitionReads)
	unchanged("after the migration's statements ran again,", visibilityRead, visibilityBefore, visibilityReads)
	rolesRead("after the migration's statements ran again,", telemetry.RoleDispatchReader)
	exec(admin, experimentStandIns...)
	for _, login := range []telemetry.Login{telemetrytest.DispatchReader, probe(telemetry.RoleDispatchReader)} {
		if got := viewStates(login); got != readsBoth {
			t.Errorf("after each view was made again in place, %s reads the two views as %q, want %q", login.User, got, readsBoth)
		}
	}
}
