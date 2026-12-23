package telemetry_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// prerequisiteEdgesMigration is the migration of the views these tests read.
const prerequisiteEdgesMigration = "20261222075634_prerequisite_edges.up.sql"

// dispatchOn adds Dispatch's event kind of issue in project (of the project where issue is empty),
// written by actor at when, through the outbox's route, as dispatch does for project TL.
func (f *timelineFixture) dispatchOn(project, issue, kind, when string, actor model.Actor, payload any) {
	f.t.Helper()
	f.event++
	event := model.Event{ID: f.event, Project: project, Type: kind, Actor: actor, CreatedAt: f.at(when), Payload: payload}
	if issue != "" {
		event.IssueKey = &issue
	}
	data, err := json.Marshal(event)
	if err != nil {
		f.t.Fatal(err)
	}
	f.publish = append(f.publish, telemetrytest.Publish{Route: "dispatch-outbox", Event: data})
}

// The stack-only fixture, every time set by hand on 2026-12-15 so each answer below is a hand count.
// No issue has a blocked_by link: TL-40, TL-41 and TL-42 of TL and PV-7 of PV (a project not marked
// public) are credited pull requests 40, 41, 42 and 50 of acme/widgets, which both projects name,
// so Dispatch appends each record below on both.
//
//   - The merge bot's groups, by judgement: 1 leaves #41 out behind the layer below it, #40, at
//     10:00; 2 again at 10:30; 3 leaves nothing out at 11:00. 4 leaves #43 out behind #42 at 13:00,
//     and 5, stamped 12:30 by a clock that runs behind, leaves nothing out. 6 leaves #44 out behind
//     #43 at 14:00, and 7, at the same 14:00, leaves nothing out. Then two runs of clocks running
//     further behind: 8 (16:00) and 9 (15:00) leave #45 out behind #44, and 10 (14:30) leaves
//     nothing out; 11 (18:00), 12 (17:30) and 13 (17:00) leave #46 out behind #45, and 14 (16:30)
//     leaves nothing out. #43 to #46 are credited to no issue, so their waits make no edge.
//   - The merge window's stack lending at 12:00, pass 20: #42 lends its rank to #40, and #41 to #50.
func prerequisiteEdgesFixture(t *testing.T) *timelineFixture {
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-15T" + hm + ":00Z" }
	bot, window := model.Actor{Kind: "system", ID: "merge-bot"}, model.Actor{Kind: "system", ID: "merge-window"}
	for _, issue := range []struct {
		project, key string
		number       int
	}{{"TL", "TL-40", 40}, {"TL", "TL-41", 41}, {"TL", "TL-42", 42}, {"PV", "PV-7", 50}} {
		f.dispatchOn(issue.project, issue.key, "issue.created", d("08:00"), person, map[string]any{"key": issue.key,
			"title": issue.key + " title", "status": "in_progress", "labels": []string{}, "blocked_by": []string{},
			"assignee": "ann@example.com", "created_at": d("08:00")})
		f.dispatchOn(issue.project, issue.key, "issue.pull_request_attribution_changed", d("08:30"), daemon,
			map[string]any{"repo": "acme/widgets", "number": issue.number, "from": "", "to": issue.key})
	}
	group := func(judgement int64, hm string, waits []mergebotstore.GroupRecordedWait) {
		payload := mergebotstore.GroupRecordedPayload{Repo: "acme/widgets", Group: uuid.New(), Judgement: judgement, PassAt: f.at(d(hm)),
			Mode: "print", Members: []mergebotstore.GroupRecordedMember{{Number: 40}}, Waits: waits}
		for _, project := range []string{"TL", "PV"} {
			f.dispatchOn(project, "", mergebotstore.GroupRecordedEventType, d(hm), bot, payload)
		}
	}
	none := []mergebotstore.GroupRecordedWait{}
	waiting := []mergebotstore.GroupRecordedWait{{Number: 41, Behind: 40}}
	group(1, "10:00", waiting)
	group(2, "10:30", waiting)
	group(3, "11:00", none)
	group(4, "13:00", []mergebotstore.GroupRecordedWait{{Number: 43, Behind: 42}})
	group(5, "12:30", none)
	group(6, "14:00", []mergebotstore.GroupRecordedWait{{Number: 44, Behind: 43}})
	group(7, "14:00", none)
	group(8, "16:00", []mergebotstore.GroupRecordedWait{{Number: 45, Behind: 44}})
	group(9, "15:00", []mergebotstore.GroupRecordedWait{{Number: 45, Behind: 44}})
	group(10, "14:30", none)
	group(11, "18:00", []mergebotstore.GroupRecordedWait{{Number: 46, Behind: 45}})
	group(12, "17:30", []mergebotstore.GroupRecordedWait{{Number: 46, Behind: 45}})
	group(13, "17:00", []mergebotstore.GroupRecordedWait{{Number: 46, Behind: 45}})
	group(14, "16:30", none)
	lending := mergewindow.StackLendingChangedPayload{Repo: "acme/widgets", Pass: 20, PassAt: f.at(d("12:00")),
		Lending: []mergewindow.StackLendingEdge{{Lower: 40, Lender: 42, Stack: 4, Trunk: "main"}, {Lower: 50, Lender: 41, Stack: 5, Trunk: "main"}}}
	for _, project := range []string{"TL", "PV"} {
		f.dispatchOn(project, "", mergewindow.StackLendingChangedEventType, d("12:00"), window, lending)
	}
	return f
}

// prerequisiteEdgesStore is a migrated store holding the fixture above, its edges stored by a
// refresh after it (refreshBlockers), the refreshes' schedules held.
func prerequisiteEdgesStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := migratedStore(t)
	holdBlockerRefreshes(t, store)
	prerequisiteEdgesFixture(t).send(store)
	refreshBlockers(t, store)
	return store
}

// The waits of acme/widgets against a hand count, each record once though both projects hold it:
// #41 behind #40 from 10:00 to 11:00 (the 10:30 group keeps it and changes nothing); #43 behind #42
// from 13:00, ended by judgement 5, whose 12:30 is behind the 13:00 it ends, so at 13:00; #44
// behind #43 at 14:00, ended by judgement 7 at the same 14:00, a record of its own; #45 behind #44
// from 16:00, and #46 behind #45 from 18:00, each ended at its start, the latest pass of the run
// that held it, though every later record of the run reads earlier; and from 12:00 #42 waiting for
// #40 and #41 for #50. No wait ends before it starts. As edges between the credited issues, with no
// blocked_by link on any of them: TL-41 blocked by TL-40 from 10:00 to 11:00 and by PV-7 from 12:00,
// and TL-42 by TL-40 from 12:00. The controls: the edges view made again with no recorded wait gives
// TL-41 and TL-42 no edge, as #11926's view read from blocked_by alone; a waits view that reads the
// newest record alone loses TL-41's ended edge to TL-40; one that orders records by their pass time
// first ends #43's wait at 14:00, after judgement 5; one that clamps an end to the record before it
// alone ends #45's and #46's waits an hour before they start; and the two records of 14:00 are two
// only by their judgements, one by their repository, source and time.
func TestAStackedPullRequestIsABlockedByEdgeWithNoLink(t *testing.T) {
	store := prerequisiteEdgesStore(t)

	const waitsQuery = "SELECT repo, source, pull_request, prerequisite, formatDateTime(from_at, '%H:%i'), formatDateTime(to_at, '%H:%i'), open, " +
		"added_event_id > 0, removed_event_id > 0 FROM events.pull_request_prerequisites ORDER BY source, pull_request, prerequisite"
	wantWaits := strings.Join([]string{
		"acme/widgets\tstack_lending\t41\t50\t12:00\t\\N\t1\t1\t0",
		"acme/widgets\tstack_lending\t42\t40\t12:00\t\\N\t1\t1\t0",
		"acme/widgets\twaits_for_layer\t41\t40\t10:00\t11:00\t0\t1\t1",
		"acme/widgets\twaits_for_layer\t43\t42\t13:00\t13:00\t0\t1\t1",
		"acme/widgets\twaits_for_layer\t44\t43\t14:00\t14:00\t0\t1\t1",
		"acme/widgets\twaits_for_layer\t45\t44\t16:00\t16:00\t0\t1\t1",
		"acme/widgets\twaits_for_layer\t46\t45\t18:00\t18:00\t0\t1\t1",
	}, "\n")
	if got := timelineRows(t, store, waitsQuery); got != wantWaits {
		t.Errorf("events.pull_request_prerequisites:\n got %s\nwant %s", got, wantWaits)
	}
	restore := changedViewOf(t, store, prerequisiteEdgesMigration, "pull_request_prerequisites", "arraySort(x -> (x.4, x.1, x.5)", "arraySort(x -> (x.1, x.4, x.5)")
	if got := timelineRows(t, store, waitsQuery); got == wantWaits {
		t.Errorf("control: events.pull_request_prerequisites that orders records by their pass time first still gives the waits")
	}
	restore()
	const spans = "SELECT pull_request, dateDiff('second', from_at, to_at) FROM events.pull_request_prerequisites " +
		"WHERE source = 'waits_for_layer' AND pull_request IN (45, 46) ORDER BY pull_request"
	if got, want := timelineRows(t, store, spans), "45\t0\n46\t0"; got != want {
		t.Errorf("the seconds of #45's and #46's waits are %q, want %q", got, want)
	}
	if got := timelineRows(t, store, "SELECT countIf(to_at < from_at) FROM events.pull_request_prerequisites"); got != "0" {
		t.Errorf("%s waits end before they start, want none", got)
	}
	restore = changedViewOf(t, store, prerequisiteEdgesMigration, "pull_request_prerequisites",
		"greatest(sets[ik.2].1,\n                        arrayMax(x -> x.1, arraySlice(sets, ik.1, greatest(ik.2 - ik.1, 1))))",
		"greatest(sets[ik.2].1, sets[ik.2 - 1].1)")
	if got, want := timelineRows(t, store, spans), "45\t-3600\n46\t-3600"; got != want {
		t.Errorf("control: the waits view that clamps an end to the record before it alone gives %q, want %q", got, want)
	}
	restore()
	const sameTime = "SELECT count(), uniqExact(repo, source, pass_at) FROM events.pull_request_prerequisite_records FINAL WHERE pass_at = '2026-12-15 14:00:00'"
	if got, want := timelineRows(t, store, sameTime), "2\t1"; got != want {
		t.Errorf("the records of 14:00 are %q (records, and keys of repository, source and time), want %q", got, want)
	}

	const edgesQuery = "SELECT issue_key, blocker_key, blocker_project, formatDateTime(from_at, '%H:%i'), formatDateTime(to_at, '%H:%i'), open, " +
		"added_by, removed_by, source, repo, pull_request, blocker_pull_request FROM events.issue_blocked_by_edges " +
		"WHERE project = 'TL' AND issue_key IN ('TL-40', 'TL-41', 'TL-42') ORDER BY issue_key, from_at, blocker_key"
	wantEdges := strings.Join([]string{
		"TL-41\tTL-40\tTL\t10:00\t11:00\t0\tsystem:merge-bot\tsystem:merge-bot\twaits_for_layer\tacme/widgets\t41\t40",
		"TL-41\tPV-7\tPV\t12:00\t\\N\t1\tsystem:merge-window\t\tstack_lending\tacme/widgets\t41\t50",
		"TL-42\tTL-40\tTL\t12:00\t\\N\t1\tsystem:merge-window\t\tstack_lending\tacme/widgets\t42\t40",
	}, "\n")
	if got := timelineRows(t, store, edgesQuery); got != wantEdges {
		t.Errorf("events.issue_blocked_by_edges of TL-40, TL-41 and TL-42:\n got %s\nwant %s", got, wantEdges)
	}

	restore = changedBlockerRules(t, store, "issue_blocked_by_edges_rules", "WHERE c.issue_key != b.issue_key", "WHERE 0")
	if got := timelineRows(t, store, edgesQuery); got != "" {
		t.Errorf("control: events.issue_blocked_by_edges with no recorded wait gives %q, want no edge, as a read of blocked_by alone", got)
	}
	restore()
	restore = changedViewOf(t, store, prerequisiteEdgesMigration, "pull_request_prerequisites",
		"arrayFilter(i -> has(sets[i].2, p) AND (i = 1 OR NOT has(sets[i - 1].2, p)), arrayEnumerate(sets))",
		"arrayFilter(i -> i = length(sets) AND has(sets[i].2, p), arrayEnumerate(sets))")
	refreshBlockers(t, store)
	if got := timelineRows(t, store, edgesQuery); strings.Contains(got, "waits_for_layer") {
		t.Errorf("control: events.pull_request_prerequisites that reads the newest record alone still finds TL-41's edge to TL-40: %q", got)
	}
	restore()
	refreshBlockers(t, store)
}

// legion_reader reads none of the recorded waits but as edges between issues: until TL is marked
// public, none; then TL-41's edge to TL-40 and TL-42's, and not TL-41's to PV-7, an issue of a
// project not marked public. Control: legion_dispatch_reader reads all three edges and the waits.
func TestLegionReaderReadsTheStackEdgesOfAPublicProjectAlone(t *testing.T) {
	store := prerequisiteEdgesStore(t)

	const counts = "SELECT (SELECT count() FROM events.issue_blocked_by_edges{suffix} WHERE project = 'TL' AND issue_key = 'TL-41'), " +
		"(SELECT count() FROM events.issue_blocked_by_edges{suffix} WHERE project = 'TL' AND issue_key = 'TL-42')"
	public, own := strings.ReplaceAll(counts, "{suffix}", "_public"), strings.ReplaceAll(counts, "{suffix}", "")
	if got, want := store.Query(t, telemetrytest.DispatchReader, own), "2\t1"; got != want {
		t.Errorf("control: legion_dispatch_reader reads %q of the edges, want %q", got, want)
	}
	if got := store.Query(t, telemetrytest.Reader, public); got != "0\t0" {
		t.Errorf("legion_reader reads %q of the public edges before TL is marked public, want none", got)
	}
	for _, view := range prerequisiteEdgesObjects {
		if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events."+view); !telemetry.IsCode(err, accessDenied) {
			t.Errorf("legion_reader reading events.%s = %v, want ACCESS_DENIED", view, err)
		}
	}
	f := newTimelineFixture(t)
	f.event = 90000
	f.dispatch("", "project.access_changed", "2026-12-16T00:00:00Z", person, map[string]any{"visibility": "public"})
	f.send(store)
	if got, want := store.Query(t, telemetrytest.Reader, public), "1\t1"; got != want {
		t.Errorf("legion_reader reads %q of the public edges once TL is marked public, want %q: all but TL-41's to PV-7", got, want)
	}
}
