package telemetry_test

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// heldRefresh is a refresh of one view that has started and stores its rows only once released.
type heldRefresh struct {
	view    string
	started chan struct{}
	release func()
}

// holdNextRefresh changes view's query so that its next refresh, once it runs, waits for an answer
// of this process before it gives its first row. The rows are those of the query the view had.
func holdNextRefresh(t *testing.T, store *telemetrytest.Store, view string) *heldRefresh {
	t.Helper()
	query, err := base64.StdEncoding.DecodeString(store.Query(t, telemetrytest.Admin, "SELECT base64Encode(as_select) FROM system.tables WHERE database = 'events' AND name = '"+view+"'"))
	if err != nil || len(query) == 0 {
		t.Fatalf("read the query of events.%s: %q, %v", view, query, err)
	}
	held := &heldRefresh{view: view, started: make(chan struct{})}
	released := make(chan struct{})
	var start sync.Once
	held.release = sync.OnceFunc(func() { close(released) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			return
		}
		start.Do(func() { close(held.started) })
		for {
			select {
			case <-released:
				return
			case <-r.Context().Done():
				return
			case <-time.After(time.Second):
				fmt.Fprintln(w, "held")
				if err := http.NewResponseController(w).Flush(); err != nil {
					return
				}
			}
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(held.release)
	for _, statement := range []string{
		"GRANT READ ON URL TO " + telemetrytest.Schema.User,
		"ALTER TABLE events." + view + " MODIFY QUERY SELECT rows.* FROM (" + string(query) + ") AS rows " +
			"CROSS JOIN (SELECT count() AS lines FROM url('" + server.URL + "/held', 'LineAsString', 'line String')) AS held",
	} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("hold the next refresh of events.%s: %v", view, err)
		}
	}
	return held
}

func (h *heldRefresh) start(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM REFRESH VIEW events."+h.view); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.started:
	case <-time.After(time.Minute):
		t.Fatalf("the refresh of events.%s did not reach its wait: %s", h.view, store.Query(t, telemetrytest.Admin,
			"SELECT status, exception FROM system.view_refreshes WHERE database = 'events' AND view = '"+h.view+"'"))
	}
}

func (h *heldRefresh) finish(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	status := "SELECT status FROM system.view_refreshes WHERE database = 'events' AND view = '" + h.view + "'"
	if got := store.Query(t, telemetrytest.Admin, status); got != "Running" {
		t.Fatalf("the refresh of events.%s that began before the upgrade is %s after it, want Running", h.view, got)
	}
	h.release()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM WAIT VIEW events."+h.view); err != nil {
		t.Fatalf("the refresh of events.%s that began before the upgrade: %v", h.view, err)
	}
}

// TestARefreshThatBeganBeforeTheUpgradeAndEndsAfterIt: ClickHouse lets a running refresh finish with
// the query it began with. Its rows carry no mark, so they show an issue's stored visits and segments
// publicly only while the store holds no private record of that issue, and the next refresh replaces
// them.
func TestARefreshThatBeganBeforeTheUpgradeAndEndsAfterIt(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), privateRecordsVersion); err != nil {
		t.Fatalf("make the schema of the release before private records: %v", err)
	}
	store.GrantReaders(t)
	store.StartReader(t)
	seedPrivateRecordPublicDerivatives(t, store, privateRecordDerivativeCases)
	refreshTimeline(t, store)
	refreshSegments(t, store)
	private, canonical := privateRecordDerivativeCases[0], privateRecordDerivativeCases[1]
	clearTimelineChanges(t, store)
	markAllTimelineIssues(t, store)
	exec := func(statement string) {
		t.Helper()
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec("INSERT INTO events.issue_ci_rows (project, issue_key, computed_at) SELECT project, issue_key, now64(3, 'UTC') FROM events.issue_timeline_rows FINAL")

	timeline, segments := holdNextRefresh(t, store, timelineRefresh), holdNextRefresh(t, store, segmentsRefresh)
	timeline.start(t, store)
	segments.start(t, store)
	migrateThrough(t, store, privateRecordsAdmittedVersion)
	upgraded := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC')")
	publishPrivateDerivatives(t, store, private)
	timeline.finish(t, store)
	segments.finish(t, store)

	exec("CREATE DATABASE control")
	tables := []struct{ name, version string }{{"issue_timeline_rows", "computed_at"}, {"visit_segment_rows", "stored_at"}}
	for _, table := range tables {
		if got := store.Query(t, telemetrytest.Admin, "SELECT count(), countIf(public_ready), max("+table.version+") < '"+upgraded+"' FROM events."+table.name+" FINAL WHERE project = 'TL'"); got != "4\t0\t1" {
			t.Fatalf("the late refresh of events.%s left (rows, marked rows, all from before the upgrade's end) %s, want 4, 0, 1", table.name, got)
		}
		exec("CREATE TABLE control." + table.name + " ENGINE = MergeTree ORDER BY issue_key AS SELECT * FROM events." + table.name + " FINAL WHERE project = 'TL'")
	}
	assertPrivateDerivativeOutputs(t, store, private, "uncomputed")
	assertPrivateDerivativeOutputs(t, store, canonical, "withheld")

	through := "SELECT max(through) FROM events.issue_timeline_rows"
	throughLate := store.Query(t, telemetrytest.Admin, through)
	refreshTimeline(t, store)
	refreshSegments(t, store)
	if got := store.Query(t, telemetrytest.Admin, through); got <= throughLate {
		t.Errorf("the refresh after the late one left its mark at %s, want past %s", got, throughLate)
	}
	assertPrivateDerivativeOutputs(t, store, private, "withheld")
	assertPrivateDerivativeOutputs(t, store, canonical, "withheld")

	marked := func(table string) string {
		t.Helper()
		return store.Query(t, telemetrytest.Admin, "SELECT public_ready FROM events."+table+" FINAL WHERE project = 'TL' AND issue_key = '"+private.issue+"'")
	}
	late := func(table struct{ name, version string }, version string) {
		t.Helper()
		exec("INSERT INTO events." + table.name + " SELECT * REPLACE (" + version + " AS " + table.version + ") FROM control." + table.name + " WHERE issue_key = '" + private.issue + "'")
	}
	for _, table := range tables {
		late(table, table.version)
	}
	for _, state := range []string{"before a merge", "after a merge"} {
		t.Run("a late row "+state, func(t *testing.T) {
			for _, table := range tables {
				if got := marked(table.name); got != "true" {
					t.Errorf("a row of events.%s written late by the refresh from before the upgrade replaced the newer one: the mark is %s, want true", table.name, got)
				}
			}
			assertPrivateDerivativeOutputs(t, store, private, "withheld")
		})
		mergeStoredRows(t, store)
	}

	for _, table := range tables {
		late(table, "(SELECT max("+table.version+") FROM events."+table.name+" WHERE project = 'TL' AND issue_key = '"+private.issue+"')")
	}
	for _, state := range []string{"before a merge", "after a merge"} {
		t.Run("a late row of the same version "+state, func(t *testing.T) {
			for _, table := range tables {
				if got := marked(table.name); got != "false" {
					t.Errorf("of two rows of events.%s with one version, the one written first is read: the mark is %s, want false", table.name, got)
				}
			}
			assertPrivateDerivativeOutputs(t, store, private, "uncomputed")
		})
		mergeStoredRows(t, store)
	}
	refreshIssue(t, store, timelineProject, private.issue)
	refreshSegments(t, store)
	assertPrivateDerivativeOutputs(t, store, private, "withheld")
}

// TestAPublicReadChoosesByEachRowsMark: a marked row shows its public arrays, also where they are
// empty; a row without the mark shows the arrays from before the mark while the store holds no
// private record of its issue, and nothing once it does. The rules on projects and repositories hold
// for both.
func TestAPublicReadChoosesByEachRowsMark(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	seedPrivateRecordPublicDerivatives(t, store, privateRecordDerivativeCases)
	visibility := []telemetry.Visibility{
		{Project: timelineProject, Visibility: model.ProjectPublic, EventID: 77},
		{Project: "HID", Visibility: model.ProjectPrivate, EventID: 78, Repositories: []string{"example/hidden"}},
	}
	see := func(project string) {
		t.Helper()
		visibility[0].Visibility = project
		store.AwaitLaterVisibilityWrite(t)
		if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), visibility); err != nil {
			t.Fatal(err)
		}
	}
	see(model.ProjectPublic)
	refreshTimeline(t, store)
	refreshSegments(t, store)
	exec := func(statement string) {
		t.Helper()
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	rewrite := func(table, version, replacements string) {
		t.Helper()
		exec("INSERT INTO events." + table + " SELECT * REPLACE (" + replacements + ", now64(3, 'UTC') AS " + version + ") FROM events." + table + " FINAL WHERE project = 'TL'")
	}
	all := func(state string) {
		t.Helper()
		for _, c := range privateRecordDerivativeCases {
			assertPrivateDerivativeOutputs(t, store, c, state)
		}
	}
	all("withheld")

	const hiddenPull = "arrayMap(s -> CAST((s.issue_type, s.position, s.from_at, s.to_at, s.minutes, s.kind, s.segment, s.state, s.person, s.detail, 'pr/example/hidden#7', s.open), toTypeName(s)), segments)"
	const repositoryRules = "SELECT (SELECT groupUniqArray(ref) FROM events.issue_timeline_public WHERE project = 'TL'), (SELECT count() FROM events.stage_visit_segments_public WHERE project = 'TL')"
	for _, mark := range []struct{ name, timeline, segments string }{
		{"marked", hiddenPull + " AS public_segments", "['example/hidden'] AS repos"},
		{"without the mark", hiddenPull + " AS segments, false AS public_ready, [] AS public_visits, [] AS public_segments",
			"['example/hidden'] AS repos, false AS public_ready, [] AS public_segments"},
	} {
		t.Run("a hidden repository in a row "+mark.name, func(t *testing.T) {
			rewrite("issue_timeline_rows", "computed_at", mark.timeline)
			rewrite("visit_segment_rows", "stored_at", mark.segments)
			if got := store.Query(t, telemetrytest.Reader, repositoryRules); got != "['']\t0" {
				t.Errorf("a wait on a hidden repository gives (references, segments) %s, want [''], 0", got)
			}
		})
		refreshIssue(t, store, timelineProject, privateRecordDerivativeCases[0].issue)
		markAllTimelineIssues(t, store)
		refreshTimeline(t, store)
		refreshSegments(t, store)
	}

	const unmarked = "false AS public_ready, [] AS public_segments"
	rewrite("visit_segment_rows", "stored_at", unmarked)
	t.Run("a segment row without the mark beside a marked timeline row", func(t *testing.T) { all("withheld") })
	rewrite("issue_timeline_rows", "computed_at", unmarked+", [] AS public_visits")
	t.Run("both rows without the mark", func(t *testing.T) { all("withheld") })
	see(model.ProjectPrivate)
	t.Run("a project made private before a refresh", func(t *testing.T) { all("hidden") })
	see(model.ProjectPublic)
	t.Run("a project made public again", func(t *testing.T) { all("withheld") })

	private, canonical := privateRecordDerivativeCases[0], privateRecordDerivativeCases[1]
	publishPrivateDerivatives(t, store, private)
	t.Run("a private record of the issue", func(t *testing.T) {
		assertPrivateDerivativeOutputs(t, store, private, "uncomputed")
		assertPrivateDerivativeOutputs(t, store, canonical, "withheld")
	})

	rewrite("issue_timeline_rows", "computed_at", "true AS public_ready")
	rewrite("visit_segment_rows", "stored_at", "true AS public_ready")
	t.Run("marked rows with empty public arrays", func(t *testing.T) { all("uncomputed") })
}
