package telemetry_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const activityIssueHoursGrantVersion = 20270102075500

const activityIssueHoursStandIn = `CREATE OR REPLACE VIEW events.activity_issue_hours_public (issue_key String, session_id String,
    worker_role String, role String, hour_ms Int64, state_names Array(String), state_ms Array(UInt64),
    published_at DateTime64(6, 'UTC'))
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT issue_key, session_id, worker_role, role, hour_ms, state_names, state_ms, published_at
FROM values('issue_key String, session_id String, worker_role String, role String, hour_ms Int64, state_names Array(String), state_ms Array(UInt64), published_at DateTime64(6, \'UTC\')',
    ('HRS-1', 'ses-a', 'implementer', '', 1798848000000, ['model', 'message_wait'], [600000, 100000], '2027-01-01 05:00:00.123456'),
    ('HRS-1', 'ses-b', 'implementer', 'task', 1798851600000, ['tool_work'], [1800000], '2027-01-01 05:00:00.123456'),
    ('HRS-2', 'ses-a', 'reviewer', '', 1798851600000, [], [], '2027-01-01 05:00:00.123456'),
    ('HRS-3', 'ses-c', 'reviewer', '', 1798851600000, ['model'], [1], '2027-01-01 05:00:00.123456'),
    ('HRS-1', 'ses-a', 'implementer', '', 1798855200000, ['model'], [1], '2027-01-01 05:00:00.123456'),
    ('OTHER-1', 'ses-d', 'implementer', '', 1798851600000, ['model'], [2], '2027-01-01 05:00:00.123456'))
WHERE startsWith(issue_key, concat({project:String}, '-'))
    AND hour_ms >= toUnixTimestamp(toStartOfHour({since:DateTime64(3, 'UTC')})) * 1000
    AND hour_ms < toUnixTimestamp({until:DateTime64(3, 'UTC')}) * 1000`

// TestTheActivityIssueHoursReadDecodesTheStoreViewAsLegionDispatch reads a stand-in of the store's
// events.activity_issue_hours_public, with its name, parameters and declared columns, on a store
// that carries every migration of the schema folder. legion_dispatch reads the hours of the
// project's issues from the hour that holds since to before until, each decoded whole, and no
// issue of another project. With the grant of the view revoked, the same read is refused (the
// control that the grant is what lets it read), and once the grant migration's statements run
// again it reads the same rows. legion_read is refused it. A project that is not a project key is
// refused before any read.
//
//nolint:paralleltest // sharedStore.Start leases one shared event store and refuses concurrent tests.
func TestTheActivityIssueHoursReadDecodesTheStoreViewAsLegionDispatch(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), activityIssueHoursStandIn); err != nil {
		t.Fatalf("make the stand-in view: %v", err)
	}
	scope := telemetry.Scope{Project: "HRS", Visible: []string{"HRS"}}
	since := time.Date(2027, 1, 2, 0, 30, 0, 0, time.UTC)
	until := time.Date(2027, 1, 2, 2, 0, 0, 0, time.UTC)
	read := func(login eventstoreaccess.Login, scope telemetry.Scope) ([]telemetry.ActivityIssueHour, error) {
		return telemetry.NewReader(telemetry.Config{URL: store.URL, Read: login}).ActivityProjectHours(t.Context(), scope, since, until)
	}
	published := time.Date(2027, 1, 1, 5, 0, 0, 123456000, time.UTC)
	want := []telemetry.ActivityIssueHour{
		{IssueKey: "HRS-1", SessionID: "ses-a", WorkerRole: "implementer", HourMs: 1798848000000,
			StateNames: []string{"model", "message_wait"}, StateMs: []uint64{600000, 100000}, PublishedAt: published},
		{IssueKey: "HRS-1", SessionID: "ses-b", WorkerRole: "implementer", Role: "task", HourMs: 1798851600000,
			StateNames: []string{"tool_work"}, StateMs: []uint64{1800000}, PublishedAt: published},
		{IssueKey: "HRS-2", SessionID: "ses-a", WorkerRole: "reviewer", HourMs: 1798851600000,
			StateNames: []string{}, StateMs: []uint64{}, PublishedAt: published},
		{IssueKey: "HRS-3", SessionID: "ses-c", WorkerRole: "reviewer", HourMs: 1798851600000,
			StateNames: []string{"model"}, StateMs: []uint64{1}, PublishedAt: published},
	}
	got, err := read(telemetrytest.DispatchReader, scope)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("legion_dispatch reads %+v (%v), want %+v", got, err, want)
	}

	revoke := "REVOKE ON CLUSTER events SELECT ON events.activity_issue_hours_public FROM " + eventstoreaccess.RoleDispatchReader
	if err := store.Client(telemetrytest.Schema).Exec(t.Context(), revoke); err != nil {
		t.Fatalf("%s: %v", revoke, err)
	}
	if _, err := read(telemetrytest.DispatchReader, scope); !eventstoreaccess.IsCode(err, accessDenied) {
		t.Errorf("control: with the grant revoked legion_dispatch reads the view: %v, want ACCESS_DENIED", err)
	}
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		t.Fatal(err)
	}
	granted := false
	for _, migration := range migrations {
		if migration.Version != activityIssueHoursGrantVersion {
			continue
		}
		statements, err := telemetry.Statements(migration.SQL)
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range statements {
			if err := store.Client(telemetrytest.Schema).Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		granted = len(statements) > 0
	}
	if !granted {
		t.Fatalf("the embedded schema holds no statement of migration %d", activityIssueHoursGrantVersion)
	}
	if got, err := read(telemetrytest.DispatchReader, scope); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("once the migration's statements ran again, legion_dispatch reads %+v (%v), want %+v", got, err, want)
	}
	if _, err := read(telemetrytest.Reader, scope); !eventstoreaccess.IsCode(err, accessDenied) {
		t.Errorf("legion_read reads the view: %v, want ACCESS_DENIED", err)
	}
	bad := telemetry.Scope{Project: "HRS') OR 1=1 --", Visible: []string{"HRS"}}
	if _, err := read(telemetrytest.DispatchReader, bad); err == nil || !strings.Contains(err.Error(), "is not a project key") {
		t.Errorf("a read of a project that is not a project key answers %v, want a refusal", err)
	}
}
