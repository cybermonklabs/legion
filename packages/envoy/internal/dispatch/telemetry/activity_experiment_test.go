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

const activityExperimentHoursGrantVersion = 20270102090021

const activityExperimentHoursStandIn = `CREATE OR REPLACE VIEW events.activity_experiment_hours_public (host String, session_id String,
    worker_role String, agent_name String, parent_session String, root_session String, hour_ms Int64, runs Array(Tuple(String, Int64, Int64)),
    actions Array(Tuple(String, Int64, Int64, UInt8)), costs Array(Tuple(Int64, Float64, UInt8)),
    published_at DateTime64(6, 'UTC'), data_from_ms Nullable(Int64), data_to_ms Nullable(Int64),
    experiment_visible Bool)
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT host, session_id, worker_role, agent_name, parent_session, root_session, hour_ms, runs, actions, costs, published_at, data_from_ms,
    data_to_ms, has({projects:Array(String)}, 'PROOF') AS experiment_visible
FROM values('tie String, host String, session_id String, worker_role String, agent_name String, parent_session String, root_session String, hour_ms Int64, runs Array(Tuple(String, Int64, Int64)), actions Array(Tuple(String, Int64, Int64, UInt8)), costs Array(Tuple(Int64, Float64, UInt8)), published_at DateTime64(6, \'UTC\'), data_from_ms Nullable(Int64), data_to_ms Nullable(Int64)',
    ('', '', '', '', '', '', '', 0, [], [], [], '1970-01-01 00:00:00', 1798761600000, 1798855000000),
    ('experiment:alpha-01', 'experiment-pods', 'e1', '', 'prover', '', 'e1', 1798848000000,
        [('model', 1798848000000, 1798849200000), ('parked', 1798849200000, 1798851600000)],
        [('lean build', 1798848600000, 1798849200000, 1)], [(1798848000000, 1.25, 0), (1798849000000, 0, 1)],
        '2027-01-02 02:00:00', 1798761600000, 1798855000000),
    ('EXP-1', 'legion-exp', 't1', 'implementer', 'task', 'r1', 'r1', 1798851600000, [('tool_work', 1798851600000, 1798852200000)], [], [],
        '2027-01-02 02:00:00', 1798761600000, 1798855000000),
    ('experiment:beta-01', 'experiment-pods', 'b1', '', '', '', 'b1', 1798848000000, [('model', 1798848000000, 1798848060000)], [], [],
        '2027-01-02 02:00:00', 1798761600000, 1798855000000),
    ('EXP-1', 'legion-exp', 't1', 'implementer', 'task', 'r1', 'r1', 1798855200000, [('model', 1798855200000, 1798855260000)], [], [],
        '2027-01-02 02:00:00', 1798761600000, 1798855000000))
WHERE (tie = '' OR tie = concat('experiment:', {experiment:String}) OR has({issues:Array(String)}, tie))
    AND hour_ms < toUnixTimestamp({until:DateTime64(3, 'UTC')}) * 1000
    AND (tie = '' OR hour_ms >= toUnixTimestamp(toStartOfHour({since:DateTime64(3, 'UTC')})) * 1000)`

// TestTheActivityExperimentHoursReadDecodesTheStoreViewAsLegionDispatch reads a stand-in of the
// store's events.activity_experiment_hours_public, with its name, parameters and declared columns,
// on a store that carries every migration of the schema folder. legion_dispatch reads one
// experiment's hour rows, the times the span rows cover, whether the experiment is visible (the
// stand-in says so only when the viewer's projects hold PROOF, so the read must pass the scope's
// visible projects), the session that started each session and its root, each run, tool call and model call
// decoded whole, and no row of another experiment or of an hour at or after until. With the grant
// of the view revoked, the same read is refused (the control that the grant is what lets it read),
// and once the grant migration's statements run again it reads the same rows. legion_read is
// refused it. An issue key of another project, or a word that is no experiment ID, is refused
// before any read.
//
//nolint:paralleltest // sharedStore.Start leases one shared event store and refuses concurrent tests.
func TestTheActivityExperimentHoursReadDecodesTheStoreViewAsLegionDispatch(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), activityExperimentHoursStandIn); err != nil {
		t.Fatalf("make the stand-in view: %v", err)
	}
	scope := telemetry.Scope{Project: "EXP", Visible: []string{"EXP"}}
	since := time.Date(2027, 1, 2, 0, 30, 0, 0, time.UTC)
	until := time.Date(2027, 1, 2, 2, 0, 0, 0, time.UTC)
	read := func(login eventstoreaccess.Login, experiment string, issues []string) (telemetry.ActivityExperimentHours, error) {
		return telemetry.NewReader(telemetry.Config{URL: store.URL, Read: login}).ActivityExperimentHours(t.Context(), scope,
			experiment, issues, since, until)
	}
	from, to := int64(1798761600000), int64(1798855000000)
	want := telemetry.ActivityExperimentHours{DataFromMs: &from, DataToMs: &to, Rows: []telemetry.ActivityExperimentHour{
		{Host: "experiment-pods", SessionID: "e1", AgentName: "prover", RootSession: "e1", HourMs: 1798848000000,
			Runs: []telemetry.ActivityRun{{State: "model", StartMs: 1798848000000, EndMs: 1798849200000},
				{State: "parked", StartMs: 1798849200000, EndMs: 1798851600000}},
			Actions: []telemetry.ActivityAction{{Class: "lean build", StartMs: 1798848600000, EndMs: 1798849200000, Begins: true}},
			Costs:   []telemetry.ActivityCost{{AtMs: 1798848000000, USD: 1.25}, {AtMs: 1798849000000, Unpriced: true}}},
		{Host: "legion-exp", SessionID: "t1", WorkerRole: "implementer", AgentName: "task", ParentSession: "r1", RootSession: "r1", HourMs: 1798851600000,
			Runs: []telemetry.ActivityRun{{State: "tool_work", StartMs: 1798851600000, EndMs: 1798852200000}}},
	}}
	got, err := read(telemetrytest.DispatchReader, "alpha-01", []string{"EXP-1"})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("legion_dispatch reads %+v (%v), want %+v", got, err, want)
	}

	wide := telemetry.Scope{Project: "EXP", Visible: []string{"EXP", "PROOF"}}
	if got, err := telemetry.NewReader(telemetry.Config{URL: store.URL, Read: telemetrytest.DispatchReader}).ActivityExperimentHours(
		t.Context(), wide, "alpha-01", []string{"EXP-1"}, since, until); err != nil || !got.ExperimentVisible {
		t.Errorf("with PROOF among the viewer's projects the read hides the experiment (%v), want it visible", err)
	}

	revoke := "REVOKE ON CLUSTER events SELECT ON events.activity_experiment_hours_public FROM " + eventstoreaccess.RoleDispatchReader
	if err := store.Client(telemetrytest.Schema).Exec(t.Context(), revoke); err != nil {
		t.Fatalf("%s: %v", revoke, err)
	}
	if _, err := read(telemetrytest.DispatchReader, "alpha-01", []string{"EXP-1"}); !eventstoreaccess.IsCode(err, accessDenied) {
		t.Errorf("control: with the grant revoked legion_dispatch reads the view: %v, want ACCESS_DENIED", err)
	}
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		t.Fatal(err)
	}
	granted := false
	for _, migration := range migrations {
		if migration.Version != activityExperimentHoursGrantVersion {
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
		t.Fatalf("the embedded schema holds no statement of migration %d", activityExperimentHoursGrantVersion)
	}
	if got, err := read(telemetrytest.DispatchReader, "alpha-01", []string{"EXP-1"}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("once the migration's statements ran again, legion_dispatch reads %+v (%v), want %+v", got, err, want)
	}
	if _, err := read(telemetrytest.Reader, "alpha-01", []string{"EXP-1"}); !eventstoreaccess.IsCode(err, accessDenied) {
		t.Errorf("legion_read reads the view: %v, want ACCESS_DENIED", err)
	}
	if _, err := read(telemetrytest.DispatchReader, "alpha-01", []string{"EXP-1", "OTHER-1"}); err == nil ||
		!strings.Contains(err.Error(), "is not an issue key of project EXP") {
		t.Errorf("a read that names an issue of another project answers %v, want a refusal", err)
	}
	if _, err := read(telemetrytest.DispatchReader, "alpha-01') OR (1=1", []string{"EXP-1"}); err == nil ||
		!strings.Contains(err.Error(), "is not an experiment ID") {
		t.Errorf("a read that names no experiment ID answers %v, want a refusal", err)
	}
}
