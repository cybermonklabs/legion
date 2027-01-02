package telemetry_test

import (
	"errors"
	"reflect"
	"slices"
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
    published_at DateTime64(6, 'UTC'), cover_from_ms Int64, cover_to_ms Int64)
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT issue_key, session_id, worker_role, role, hour_ms, state_names, state_ms, published_at, cover_from_ms, cover_to_ms
FROM (
    SELECT issue_key, session_id, worker_role, role, hour_ms, state_names, state_ms, published_at,
        hour_ms AS cover_from_ms, hour_ms + 3600000 AS cover_to_ms
    FROM values('issue_key String, session_id String, worker_role String, role String, hour_ms Int64, state_names Array(String), state_ms Array(UInt64), published_at DateTime64(6, \'UTC\')',
        ('HRS-1', 'ses-a', 'implementer', '', 1798848000000, ['model', 'message_wait'], [600000, 100000], '2027-01-01 05:00:00.123456'),
        ('HRS-1', 'ses-b', 'implementer', 'task', 1798851600000, ['tool_work'], [1800000], '2027-01-01 05:00:00.123456'),
        ('HRS-2', 'ses-a', 'reviewer', '', 1798851600000, [], [], '2027-01-01 05:00:00.123456'),
        ('HRS-3', 'ses-c', 'reviewer', '', 1798851600000, ['model'], [1], '2027-01-01 05:00:00.123456'),
        ('HRS-1', 'ses-a', 'implementer', '', 1798855200000, ['model'], [1], '2027-01-01 05:00:00.123456'),
        ('OTHER-1', 'ses-d', 'implementer', '', 1798851600000, ['model'], [2], '2027-01-01 05:00:00.123456'))
    UNION ALL
    SELECT c.1, c.2, '', '', intDiv(toUnixTimestamp64Milli(c.3), 3600000) * 3600000, ['model'], [1],
        toDateTime64('2027-01-01 05:00:00.123456', 6, 'UTC'), toUnixTimestamp64Milli(c.3), toUnixTimestamp64Milli(c.4)
    FROM (SELECT arrayJoin({claims:Array(Tuple(String, String, DateTime64(3, 'UTC'), DateTime64(3, 'UTC')))}) AS c)
)
WHERE startsWith(issue_key, concat({project:String}, '-'))
    AND hour_ms >= toUnixTimestamp(toStartOfHour({since:DateTime64(3, 'UTC')})) * 1000
    AND hour_ms < toUnixTimestamp({until:DateTime64(3, 'UTC')}) * 1000`

// TestTheActivityIssueHoursReadDecodesTheStoreViewAsLegionDispatch reads a stand-in of the store's
// events.activity_issue_hours_public, with its name, parameters and declared columns, on a store
// that carries every migration of the schema folder. legion_dispatch reads the hours of the
// project's issues from the hour that holds since to before until, each decoded whole with the
// part of the hour it covers, and no issue of another project; the stand-in gives back each claim
// the read passes as one row, so a session name with a quote comes back whole. With the grant of the view revoked, the same read is refused (the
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
	claims := []telemetry.ActivityClaim{{IssueKey: "HRS-4", SessionID: "ses-'q\\", From: time.Date(2027, 1, 2, 1, 15, 0, 0, time.UTC),
		To: time.Date(2027, 1, 2, 1, 40, 0, 0, time.UTC)}}
	read := func(login eventstoreaccess.Login, scope telemetry.Scope) ([]telemetry.ActivityIssueHour, error) {
		return telemetry.NewReader(telemetry.Config{URL: store.URL, Read: login}).ActivityProjectHours(t.Context(), scope, since, until, claims)
	}
	published := time.Date(2027, 1, 1, 5, 0, 0, 123456000, time.UTC)
	want := []telemetry.ActivityIssueHour{
		{IssueKey: "HRS-1", SessionID: "ses-a", WorkerRole: "implementer", HourMs: 1798848000000,
			StateNames: []string{"model", "message_wait"}, StateMs: []uint64{600000, 100000}, PublishedAt: published,
			CoverFromMs: 1798848000000, CoverToMs: 1798851600000},
		{IssueKey: "HRS-1", SessionID: "ses-b", WorkerRole: "implementer", Role: "task", HourMs: 1798851600000,
			StateNames: []string{"tool_work"}, StateMs: []uint64{1800000}, PublishedAt: published,
			CoverFromMs: 1798851600000, CoverToMs: 1798855200000},
		{IssueKey: "HRS-2", SessionID: "ses-a", WorkerRole: "reviewer", HourMs: 1798851600000,
			StateNames: []string{}, StateMs: []uint64{}, PublishedAt: published, CoverFromMs: 1798851600000, CoverToMs: 1798855200000},
		{IssueKey: "HRS-3", SessionID: "ses-c", WorkerRole: "reviewer", HourMs: 1798851600000,
			StateNames: []string{"model"}, StateMs: []uint64{1}, PublishedAt: published, CoverFromMs: 1798851600000, CoverToMs: 1798855200000},
		{IssueKey: "HRS-4", SessionID: "ses-'q\\", HourMs: 1798851600000,
			StateNames: []string{"model"}, StateMs: []uint64{1}, PublishedAt: published, CoverFromMs: 1798852500000, CoverToMs: 1798854000000},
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
	grantActivityIssueHours(t, store)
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

// TestTheActivityIssueHoursReadRefusesClaimsAboveItsBoundBeforeAnyRead passes claims whose text
// passes telemetry.MaxActivityClaimBytes, and a claim of another project: each read is refused
// before it reaches the store, the first with an error that wraps telemetry.ErrTooManyClaims. The
// control reads fewer of the same claims, under the bound, from a store that is not there, and is
// refused for the store alone.
func TestTheActivityIssueHoursReadRefusesClaimsAboveItsBoundBeforeAnyRead(t *testing.T) {
	reader := telemetry.NewReader(telemetry.Config{URL: "http://127.0.0.1:1", Read: telemetrytest.DispatchReader})
	scope := telemetry.Scope{Project: "HRS", Visible: []string{"HRS"}}
	at := time.Date(2027, 1, 2, 1, 0, 0, 0, time.UTC)
	claimsOf := func(count int, session string) []telemetry.ActivityClaim {
		claims := make([]telemetry.ActivityClaim, count)
		for i := range claims {
			claims[i] = telemetry.ActivityClaim{IssueKey: "HRS-1", SessionID: session, From: at, To: at.Add(time.Hour)}
		}
		return claims
	}
	long := strings.Repeat("s", 1000)
	for _, c := range []struct {
		name         string
		over, within []telemetry.ActivityClaim
	}{
		{"bytes", claimsOf(130, long), claimsOf(120, long)},
	} {
		_, err := reader.ActivityProjectHours(t.Context(), scope, at, at.Add(time.Hour), c.over)
		if !errors.Is(err, telemetry.ErrTooManyClaims) {
			t.Errorf("a read above the bound by %s answers %v, want ErrTooManyClaims", c.name, err)
		}
		_, err = reader.ActivityProjectHours(t.Context(), scope, at, at.Add(time.Hour), c.within)
		if err == nil || errors.Is(err, telemetry.ErrTooManyClaims) {
			t.Errorf("control: a read within the bound by %s answers %v, want the refusal of the missing store alone", c.name, err)
		}
	}
	other := []telemetry.ActivityClaim{{IssueKey: "OTHER-1", SessionID: "ses-a", From: at, To: at.Add(time.Hour)}}
	if _, err := reader.ActivityProjectHours(t.Context(), scope, at, at.Add(time.Hour), other); err == nil ||
		!strings.Contains(err.Error(), "is not of an issue of project HRS") {
		t.Errorf("a claim of another project answers %v, want a refusal", err)
	}
}

const (
	unknownTableFunction = 46
	unknownIdentifier    = 47
)

const activityIssueHoursWithoutClaims = `CREATE OR REPLACE VIEW events.activity_issue_hours_public (issue_key String, session_id String,
    worker_role String, role String, hour_ms Int64, state_names Array(String), state_ms Array(UInt64),
    published_at DateTime64(6, 'UTC'))
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT issue_key, session_id, worker_role, role, hour_ms, state_names, state_ms, published_at
FROM values('issue_key String, session_id String, worker_role String, role String, hour_ms Int64, state_names Array(String), state_ms Array(UInt64), published_at DateTime64(6, \'UTC\')',
    ('HRS-1', 'ses-a', 'implementer', '', 1798848000000, ['model'], [600000], '2027-01-01 05:00:00.123456'))
WHERE startsWith(issue_key, concat({project:String}, '-'))
    AND hour_ms >= toUnixTimestamp(toStartOfHour({since:DateTime64(3, 'UTC')})) * 1000
    AND hour_ms < toUnixTimestamp({until:DateTime64(3, 'UTC')}) * 1000`

// TestTheActivityIssueHoursReadIsRefusedWhileTheStoreHasNoViewOrAnOlderOne reads the chart's hours
// as legion_dispatch from a store that carries every migration of the schema folder while the store
// has not made events.activity_issue_hours_public yet, and then while it holds the older view that
// takes no claims and gives no cover columns. The grant migration applies again while the view is
// missing. Each read is refused with the store's own exception, UNKNOWN_FUNCTION for the missing
// view and UNKNOWN_IDENTIFIER for the older one, which ignores the claims it does not know and
// lacks the cover columns the read names; the older view answers its own columns to the same login,
// so the refusal comes from those columns and not from the grant. The control reads the same claims
// once the view has its current parameters and columns, and gets its rows.
//
//nolint:paralleltest // sharedStore.Start leases one shared event store and refuses concurrent tests.
func TestTheActivityIssueHoursReadIsRefusedWhileTheStoreHasNoViewOrAnOlderOne(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), "DROP VIEW IF EXISTS events.activity_issue_hours_public"); err != nil {
		t.Fatalf("drop the view: %v", err)
	}
	grantActivityIssueHours(t, store)
	scope := telemetry.Scope{Project: "HRS", Visible: []string{"HRS"}}
	since := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	until := since.Add(2 * time.Hour)
	claims := []telemetry.ActivityClaim{{IssueKey: "HRS-4", SessionID: "ses-c", From: since, To: since.Add(time.Hour)}}
	reader := telemetry.NewReader(telemetry.Config{URL: store.URL, Read: telemetrytest.DispatchReader})
	read := func() ([]telemetry.ActivityIssueHour, error) {
		return reader.ActivityProjectHours(t.Context(), scope, since, until, claims)
	}
	if rows, err := read(); !eventstoreaccess.IsCode(err, unknownTableFunction) {
		t.Errorf("with no view legion_dispatch reads %+v (%v), want UNKNOWN_FUNCTION", rows, err)
	}

	if err := admin.Exec(t.Context(), activityIssueHoursWithoutClaims); err != nil {
		t.Fatalf("make the older view: %v", err)
	}
	if rows, err := read(); !eventstoreaccess.IsCode(err, unknownIdentifier) || !strings.Contains(err.Error(), "cover_from_ms") {
		t.Errorf("with the older view legion_dispatch reads %+v (%v), want UNKNOWN_IDENTIFIER for cover_from_ms", rows, err)
	}
	older, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), "SELECT issue_key FROM "+
		"events.activity_issue_hours_public(project = 'HRS', since = '2027-01-02 00:00:00.000', until = '2027-01-02 02:00:00.000', "+
		"claims = []) FORMAT JSONEachRow")
	if err != nil || strings.TrimSpace(older) != `{"issue_key":"HRS-1"}` {
		t.Errorf("legion_dispatch reads the older view's own columns as %q (%v), want its one row", older, err)
	}

	if err := admin.Exec(t.Context(), activityIssueHoursStandIn); err != nil {
		t.Fatalf("make the stand-in view: %v", err)
	}
	rows, err := read()
	claimed := slices.ContainsFunc(rows, func(row telemetry.ActivityIssueHour) bool {
		return row.IssueKey == "HRS-4" && row.SessionID == "ses-c" && row.CoverFromMs == since.UnixMilli() &&
			row.CoverToMs == since.Add(time.Hour).UnixMilli()
	})
	if err != nil || len(rows) != 5 || !claimed {
		t.Errorf("control: with the current view legion_dispatch reads %+v (%v), want the four span rows of HRS in the two "+
			"hours and the claim's row", rows, err)
	}
}

func grantActivityIssueHours(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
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
}
