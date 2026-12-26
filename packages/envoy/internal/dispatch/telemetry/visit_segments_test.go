package telemetry_test

import (
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/testnatsstream"
)

// visitSegmentsFixture is TL-81, an issue of two stage visits whose times hold each segment, every
// time set by hand so each number is a hand count:
//
//   - the implementer's visit, 10:00 to 12:00 (7,200 s): a job of acme/widgets#81 queued 10:10,
//     started 10:15 and done 10:40, and a jobless workflow attempt 11:00 to 11:10, so 2,400 s of
//     CI (300 queue, 1,500 run, 600 unsplit); a stay in the merge queue 10:30 to 10:50, of which
//     CI takes 10:30 to 10:40; the spec step's design gate closed 11:05 to 11:40, of which CI takes
//     11:05 to 11:10; the criteria step's gate closed at 11:45 and never opened again by step, which
//     the issue's stepless designGate change at 11:50 ends; the root waiting on a person's review of
//     a spec version 11:55 to 11:58. So ci 2,400, merge_queue 600, spec_lock 1,800 + 300 + 180 =
//     2,280, and other 1,920;
//   - the reviewer's visit, 12:30 to 13:00 (1,800 s): the pull request back in the queue from 12:40
//     with no end, so merge_queue 1,200 and other 600.
//
// It answers the fixture and the CI lane's rows, which the admin login inserts.
func visitSegmentsFixture(t *testing.T) (*timelineFixture, []string) {
	f := newTimelineFixture(t)
	at := func(hm string) string { return "2026-12-14T" + hm + ":00Z" }
	spec := []string{"type:spec-change"}
	f.issue("TL-81", "issue.created", at("09:00"), at("09:00"), "in_progress", spec, []string{}, "ann@example.com")
	f.dispatch("TL-81", "issue.pull_request_attribution_changed", at("09:00"), daemon, map[string]any{"repo": "acme/widgets", "number": 81, "from": "", "to": "TL-81"})
	f.pullRequest(81, "opened", at("09:30"), at("09:30"), nil, false)
	f.comment("TL-81", at("10:00"), farm, "Stage started: implementer tl-81-implementer\nSession: ses_impl81\nModel: model-a")
	f.pullRequest(81, "enqueued", at("10:30"), at("09:30"), nil, false)
	f.pullRequest(81, "dequeued", at("10:50"), at("09:30"), map[string]any{"reason": "CI_FAILURE"}, false)
	f.state("TL-81", at("11:05"), map[string]any{"field": "designGate", "step": "spec", "old": nil, "new": "closed"})
	f.state("TL-81", at("11:40"), map[string]any{"field": "designGate", "step": "spec", "old": "closed", "new": "open"})
	f.state("TL-81", at("11:45"), map[string]any{"field": "designGate", "step": "criteria", "old": nil, "new": "closed"})
	// The one designGate change of a daemon that keeps no gate by step: it ends every step's gate.
	f.state("TL-81", at("11:50"), map[string]any{"field": "designGate", "old": nil, "new": "open"})
	gate := map[string]any{"kind": "gate", "gateVersion": 2, "artifactId": "doc-81", "since": at("11:55")}
	f.state("TL-81", at("11:55"), change("waitingOn", nil, gate))
	f.state("TL-81", at("11:58"), change("waitingOn", gate, nil))
	f.comment("TL-81", at("12:00"), farm, "Stage ended: tl-81-implementer, exit 0")
	f.comment("TL-81", at("12:30"), farm, "Stage started: reviewer tl-81-reviewer\nSession: ses_rev81\nModel: model-c")
	f.pullRequest(81, "enqueued", at("12:40"), at("09:30"), nil, false)
	f.comment("TL-81", at("13:00"), farm, "Stage ended: tl-81-reviewer, exit 0")
	const head = "1111111111111111111111111111111111111111"
	return f, []string{
		`INSERT INTO events.ci_jobs (repository,run_id,run_attempt,job_id,action,action_rank,status,conclusion,name,head_sha,created_at,started_at,completed_at,delivery_id,received_at,written_at) VALUES
('acme/widgets',81,1,8101,'completed',4,'completed','success','build','` + head + `','2026-12-14 10:10:00','2026-12-14 10:15:00','2026-12-14 10:40:00','j81','2026-12-14 10:40:00','2026-12-14 10:40:00')`,
		`INSERT INTO events.ci_runs (repository,run_id,run_attempt,action,action_rank,status,conclusion,name,head_sha,created_at,run_started_at,updated_at,delivery_id,received_at,written_at) VALUES
('acme/widgets',81,1,'completed',3,'completed','success','build','` + head + `','2026-12-14 10:10:00','2026-12-14 10:10:00','2026-12-14 10:40:00','r81','2026-12-14 10:40:00','2026-12-14 10:40:00'),
('acme/widgets',82,1,'completed',3,'completed','success','no jobs','` + head + `','2026-12-14 11:00:00','2026-12-14 11:00:00','2026-12-14 11:10:00','r82','2026-12-14 11:10:00','2026-12-14 11:10:00')`,
	}
}

// visitSegmentsQuery reads TL-81's segments, a line per visit and segment.
const visitSegmentsQuery = "SELECT stage, visit, segment, seconds, visit_seconds, " +
	"arrayMap(s -> concat(formatDateTime(s.1, '%H:%i'), '-', formatDateTime(s.2, '%H:%i')), spans) " +
	"FROM events.stage_visit_segments(project = 'TL', issue_key = 'TL-81') ORDER BY started_at, indexOf(['ci', 'merge_queue', 'spec_lock', 'other'], segment)"

// Each visit's segments add up to the visit, each moment in the first segment that covers it, and
// the visits' CI seconds are the issue's CI total (events.issue_ci_totals), all of whose CI falls in
// the first visit. The visits come from the issue's stored row, so the refresh runs once the
// fixture is in. The controls: the merge queue's stay counted beside CI rather than under it reads
// 600 s more than the visit; the public view keeps the issue out before any snapshot, while the
// project is private, and when its pull request's repository is private.
func TestStageVisitSegmentsAddUpToTheVisit(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	f, inserts := visitSegmentsFixture(t)
	f.send(store)
	admin := store.Client(telemetrytest.Admin)
	for _, insert := range inserts {
		if err := admin.Exec(t.Context(), insert); err != nil {
			t.Fatal(err)
		}
	}
	refreshTimeline(t, store)
	refreshCI(t, store)
	refreshSegments(t, store)

	want := strings.Join([]string{
		"implementer\t1\tci\t2400\t7200\t['10:10-10:40','11:00-11:10']",
		"implementer\t1\tmerge_queue\t600\t7200\t['10:40-10:50']",
		"implementer\t1\tspec_lock\t2280\t7200\t['11:10-11:40','11:45-11:50','11:55-11:58']",
		"implementer\t1\tother\t1920\t7200\t['10:00-10:10','10:50-11:00','11:40-11:45','11:50-11:55','11:58-12:00']",
		"reviewer\t1\tci\t0\t1800\t[]",
		"reviewer\t1\tmerge_queue\t1200\t1800\t['12:40-13:00']",
		"reviewer\t1\tspec_lock\t0\t1800\t[]",
		"reviewer\t1\tother\t600\t1800\t['12:30-12:40']",
	}, "\n")
	if got := timelineRows(t, store, visitSegmentsQuery); got != want {
		t.Errorf("TL-81's visit segments:\ngot  %q\nwant %q", got, want)
	}

	const sums = "SELECT stage, sum(seconds) = any(visit_seconds) FROM events.stage_visit_segments(project = 'TL', issue_key = 'TL-81') GROUP BY stage ORDER BY stage"
	if got, want := timelineRows(t, store, sums), "implementer\t1\nreviewer\t1"; got != want {
		t.Errorf("each visit's segments sum to the visit: got %q, want %q", got, want)
	}

	const ciBoth = "SELECT (SELECT sumIf(seconds, segment = 'ci') FROM events.stage_visit_segments(project = 'TL', issue_key = 'TL-81')), " +
		"(SELECT observed_queue_seconds + observed_run_seconds + observed_unsplit_seconds FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-81'))"
	if got, want := timelineRows(t, store, ciBoth), "2400\t2400"; got != want {
		t.Errorf("the visits' CI seconds and the issue's CI time: got %q, want %q", got, want)
	}

	// The control: the queue's stay inside the first visit, 10:30 to 10:50, counted whole beside CI.
	const twice = "SELECT sumIf(seconds, segment != 'merge_queue') + (" +
		"SELECT sum(dateDiff('second', greatest(s.1, toDateTime64('2026-12-14 10:00:00', 3, 'UTC')), least(ifNull(s.2, toDateTime64('2200-01-01 00:00:00', 3, 'UTC')), toDateTime64('2026-12-14 12:00:00', 3, 'UTC')))) " +
		"FROM events.issue_pull_requests ARRAY JOIN queue_stays AS s WHERE project = 'TL' AND issue_key = 'TL-81' " +
		"AND s.1 < toDateTime64('2026-12-14 12:00:00', 3, 'UTC') AND ifNull(s.2, toDateTime64('2200-01-01 00:00:00', 3, 'UTC')) > toDateTime64('2026-12-14 10:00:00', 3, 'UTC')), " +
		"any(visit_seconds) FROM events.stage_visit_segments(project = 'TL', issue_key = 'TL-81') WHERE stage = 'implementer'"
	if got, want := timelineRows(t, store, twice), "7800\t7200"; got != want {
		t.Errorf("control: the queue counted beside CI reads %q, want 7800 against the visit's 7200", got)
	}

	const public = "SELECT count() FROM events.stage_visit_segments_public WHERE project = 'TL' AND issue_key = 'TL-81'"
	if got := store.Query(t, telemetrytest.Reader, public); got != "0" {
		t.Errorf("without a visibility snapshot the reader sees %s rows, want none", got)
	}
	snapshot := func(event uint64, projects ...telemetry.Visibility) {
		t.Helper()
		for i := range projects {
			projects[i].EventID = event
		}
		if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), projects); err != nil {
			t.Fatal(err)
		}
	}
	snapshot(90001, telemetry.Visibility{Project: "TL", Visibility: "private"})
	if got := store.Query(t, telemetrytest.Reader, public); got != "0" {
		t.Errorf("a private project's issue: the reader sees %s rows, want none", got)
	}
	snapshot(90002, telemetry.Visibility{Project: "TL", Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}})
	if got := store.Query(t, telemetrytest.Reader, public); got != "8" {
		t.Errorf("a public project's issue: the reader sees %s rows, want 8", got)
	}
	snapshot(90003, telemetry.Visibility{Project: "TL", Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}},
		telemetry.Visibility{Project: "PV", Visibility: "private", Repositories: []string{"acme/widgets"}})
	if got := store.Query(t, telemetrytest.Reader, public); got != "0" {
		t.Errorf("an issue whose pull request is in a private repository: the reader sees %s rows, want none", got)
	}
	if os.Getenv("TASK42_WITNESS") == "1" {
		for _, statement := range []string{
			"CREATE TABLE events.task42_probe_table (n UInt8) ENGINE = MergeTree ORDER BY n",
			"CREATE VIEW events.task42_probe_view AS SELECT 1",
			"CREATE ROLE task42_probe_role",
		} {
			if err := admin.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
		if got := store.Query(t, telemetrytest.Admin, task42ProbeObjects); got != "3" {
			t.Fatalf("TASK42_CONTROL did not see all three planted ClickHouse objects: %s", got)
		}
		if _, err := store.JS.Publish("notifications.legion.fixture-probe.state", []byte("task42 fixture probe")); err != nil {
			t.Fatal(err)
		}
		if _, err := store.JS.GetLastMsg(testnatsstream.NotificationsStream, "notifications.legion.fixture-probe.state"); err != nil {
			t.Fatalf("TASK42_CONTROL did not see the planted notification: %v", err)
		}
		t.Log("TASK42_CONTROL saw three database objects and one notification")
	}
}

const task42ProbeObjects = `SELECT
    (SELECT count() FROM system.tables WHERE database = 'events' AND name IN ('task42_probe_table', 'task42_probe_view'))
    + (SELECT count() FROM system.roles WHERE name = 'task42_probe_role')`

// gateChange is one designGate change of the state lane at hm on 2026-12-15; step "" is a stepless
// change, which a daemon that keeps one gate per issue writes.
type gateChange struct {
	hm, step string
	from, to any
}

// stepGateFixture is five issues, each one architect's visit 10:00 to 11:00, with these design
// gate changes, each in a message of its own, in this order:
//   - TL-82: the spec step closed at 10:10, then a stepless change to null at 10:20;
//   - TL-83: the spec step closed at 10:10, then a stepless change to open at 10:10, later in the
//     lane's order at the same instant;
//   - TL-84: the spec step closed at 10:10, then a stepless change to closed at 10:20, never opened;
//   - TL-85: a stepless change to closed at 10:10 (the owner's work started before the person's
//     approval), then to open at 10:40 (the approval);
//   - TL-86: only a stepless change to open at 10:20 (the approval came first).
func stepGateFixture(t *testing.T) *timelineFixture {
	f := newTimelineFixture(t)
	at := func(hm string) string { return "2026-12-15T" + hm + ":00Z" }
	for _, c := range []struct {
		issue   string
		changes []gateChange
	}{
		{"TL-82", []gateChange{{"10:10", "spec", nil, "closed"}, {"10:20", "", nil, nil}}},
		{"TL-83", []gateChange{{"10:10", "spec", nil, "closed"}, {"10:10", "", nil, "open"}}},
		{"TL-84", []gateChange{{"10:10", "spec", nil, "closed"}, {"10:20", "", nil, "closed"}}},
		{"TL-85", []gateChange{{"10:10", "", nil, "closed"}, {"10:40", "", "closed", "open"}}},
		{"TL-86", []gateChange{{"10:20", "", nil, "open"}}},
	} {
		launch := strings.ToLower(c.issue) + "-architect"
		f.issue(c.issue, "issue.created", at("09:00"), at("09:00"), "in_progress", []string{"type:spec-change"}, []string{}, "ann@example.com")
		f.comment(c.issue, at("10:00"), farm, "Stage started: architect "+launch+"\nSession: ses_"+launch+"\nModel: model-a")
		for _, g := range c.changes {
			change := map[string]any{"field": "designGate", "old": g.from, "new": g.to}
			if g.step != "" {
				change["step"] = g.step
			}
			f.state(c.issue, at(g.hm), change)
		}
		f.comment(c.issue, at("11:00"), farm, "Stage ended: "+launch+", exit 0")
	}
	return f
}

// A stepless designGate change ends a step's spec lock whatever its value, null among them, and a
// change later in the lane's order at the same instant ends it there. A stepless change to closed
// holds the issue's work until its next stepless change to another value, and a stepless open
// alone holds nothing. So spec_lock reads 600, 0, 600 + 2,400 (the step's gate, then the stepless
// hold to the visit's end), 1,800 and 0 s of each one-hour visit.
func TestStageVisitSegmentsSpecLockFollowsTheDesignGateChanges(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	stepGateFixture(t).send(store)
	refreshTimeline(t, store)
	refreshSegments(t, store)
	for issue, want := range map[string]string{"TL-82": "600\t3000", "TL-83": "0\t3600", "TL-84": "3000\t600", "TL-85": "1800\t1800", "TL-86": "0\t3600"} {
		query := "SELECT sumIf(seconds, segment = 'spec_lock'), sumIf(seconds, segment = 'other') FROM events.stage_visit_segments(project = 'TL', issue_key = '" + issue + "')"
		if got := timelineRows(t, store, query); got != want {
			t.Errorf("%s's spec_lock and other seconds: got %q, want %q", issue, got, want)
		}
	}
}

// 8,000 jobs, seeded as TestIssueCIWaitUnionsManyJobs seeds them (a one-second queue and a
// one-second run each, end to end from 10:00 to 14:26:40), inside one visit of 10:00 to 15:00: the
// segments answer under legion_dispatch_reader's limits, the CI in one span of 16,000 s and the
// rest of the visit, 2,000 s, in other. The cut grows with the claims, not with claims times cuts:
// a cut that filtered every claim for every piece needed 1.93 GiB here.
func TestStageVisitSegmentsReadManyJobsUnderTheReaderLimits(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	at := func(hm string) string { return "2026-12-16T" + hm + ":00Z" }
	f.issue("TL-87", "issue.created", at("09:00"), at("09:00"), "in_progress", []string{"type:proof"}, []string{}, "")
	f.dispatch("TL-87", "issue.pull_request_attribution_changed", at("09:00"), daemon, map[string]any{"repo": "acme/many", "number": 87, "to": "TL-87"})
	f.github("pull_request", at("09:00"), map[string]any{
		"action": "opened", "number": 87,
		"pull_request": map[string]any{"number": 87, "state": "open", "head": map[string]any{"sha": "8787878787878787878787878787878787878787", "ref": "work"}},
		"repository":   map[string]any{"full_name": "acme/many"}, "sender": map[string]any{"login": "octo"},
	})
	f.comment("TL-87", at("10:00"), farm, "Stage started: implementer tl-87-implementer\nSession: ses_impl87\nModel: model-a")
	f.comment("TL-87", at("15:00"), farm, "Stage ended: tl-87-implementer, exit 0")
	f.send(store)
	const insert = `INSERT INTO events.ci_jobs_by_head (repository,head_sha,job_id,run_id,run_attempt,action_rank,status,conclusion,name,created_at,started_at,completed_at,received_at)
SELECT 'acme/many','8787878787878787878787878787878787878787',number+1,number+1,1,4,'completed','success','job',
    toDateTime64('2026-12-16 10:00:00',3,'UTC')+toIntervalSecond(number*2),
    toDateTime64('2026-12-16 10:00:00',3,'UTC')+toIntervalSecond(number*2+1),
    toDateTime64('2026-12-16 10:00:00',3,'UTC')+toIntervalSecond(number*2+2),now64(3)
FROM numbers(8000)`
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), insert); err != nil {
		t.Fatal(err)
	}
	refreshTimeline(t, store)
	refreshCI(t, store)
	refreshSegments(t, store)
	const query = "SELECT segment, seconds, visit_seconds, length(spans) FROM events.stage_visit_segments(project = 'TL', issue_key = 'TL-87') " +
		"ORDER BY indexOf(['ci', 'merge_queue', 'spec_lock', 'other'], segment)"
	want := "ci\t16000\t18000\t1\nmerge_queue\t0\t18000\t0\nspec_lock\t0\t18000\t0\nother\t2000\t18000\t1"
	if got := timelineRows(t, store, query); got != want {
		t.Errorf("TL-87's segments under the reader's limits:\ngot  %q\nwant %q", got, want)
	}
}

// An open visit's segments run to the read, and an issue whose CI row alone changed is cut again:
// TL-88's implementer visit starts at 10:00 and never ends, and its pull request acme/open#88 has no
// CI, so the cut holds no ci time and the visit runs to the read in other. Then a job on the pull
// request's head queues at 10:05, starts at 10:10 and ends at 10:20, and the CI refresh stores it:
// the control is the stored cut before the segment refresh runs again, still with no ci time; once
// it runs, ci holds the job's 900 s. In each read the visit's segments sum to its visit_seconds, and
// the last span ends where visit_seconds does, at the read, not at the end the cut gives an open visit.
// Read with the view's clock at 2400-01-01, past any fixed end a cut could give an open visit, the
// visit still runs to the read, as it did when each read cut it: a cut that ended an open visit at
// 2200-01-01 or 2299-12-31 gave it fewer segment seconds than visit_seconds after that instant.
func TestStageVisitSegmentsRunAnOpenVisitToTheReadAndCutANewCIRowAgain(t *testing.T) {
	store := migratedStore(t)
	if os.Getenv("TASK42_WITNESS") == "1" {
		got := store.Query(t, telemetrytest.Admin, task42ProbeObjects)
		stream, err := store.JS.StreamInfo(testnatsstream.NotificationsStream)
		if err != nil {
			t.Fatal(err)
		}
		if got != "0" || stream.State.Msgs != 0 {
			t.Fatalf("TASK42_ISOLATION inherited %s ClickHouse objects and %d NATS messages", got, stream.State.Msgs)
		}
		t.Log("TASK42_ISOLATION restored private state: zero planted ClickHouse objects and zero NATS messages")
	}
	holdTimelineRefreshes(t, store)
	f := newTimelineFixture(t)
	at := func(hm string) string { return "2026-12-17T" + hm + ":00Z" }
	f.issue("TL-88", "issue.created", at("09:00"), at("09:00"), "in_progress", []string{"type:proof"}, []string{}, "")
	f.dispatch("TL-88", "issue.pull_request_attribution_changed", at("09:00"), daemon, map[string]any{"repo": "acme/open", "number": 88, "to": "TL-88"})
	f.github("pull_request", at("09:00"), map[string]any{
		"action": "opened", "number": 88,
		"pull_request": map[string]any{"number": 88, "state": "open", "head": map[string]any{"sha": "8888888888888888888888888888888888888888", "ref": "work"}},
		"repository":   map[string]any{"full_name": "acme/open"}, "sender": map[string]any{"login": "octo"},
	})
	f.comment("TL-88", at("10:00"), farm, "Stage started: implementer tl-88-implementer\nSession: ses_impl88\nModel: model-a")
	f.send(store)
	refreshTimeline(t, store)
	refreshCI(t, store)
	refreshSegments(t, store)
	const query = "SELECT sumIf(seconds, segment = 'ci'), round(sum(seconds), 3) = round(any(visit_seconds), 3), " +
		"any(visit_seconds) = dateDiff('millisecond', any(started_at), max(arrayMax(arrayMap(s -> s.2, spans)))) / 1000, " +
		"toYear(max(arrayMax(arrayMap(s -> s.2, spans)))) < 2100 " +
		"FROM events.stage_visit_segments(project = 'TL', issue_key = 'TL-88') WHERE notEmpty(spans)"
	if got, want := timelineRows(t, store, query), "0\t1\t1\t1"; got != want {
		t.Fatalf("TL-88's open visit with no CI: got %q, want %q", got, want)
	}
	const job = `INSERT INTO events.ci_jobs_by_head (repository,head_sha,job_id,run_id,run_attempt,action_rank,status,conclusion,name,created_at,started_at,completed_at,received_at)
VALUES ('acme/open','8888888888888888888888888888888888888888',8801,8801,1,4,'completed','success','job','2026-12-17 10:05:00','2026-12-17 10:10:00','2026-12-17 10:20:00',now64(3))`
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	refreshCI(t, store)
	if got, want := timelineRows(t, store, query), "0\t1\t1\t1"; got != want {
		t.Fatalf("control: TL-88's cut before the segment refresh runs again: got %q, want %q", got, want)
	}
	refreshSegments(t, store)
	if got, want := timelineRows(t, store, query), "900\t1\t1\t1"; got != want {
		t.Errorf("TL-88's open visit cut again after its CI row changed: got %q, want %q", got, want)
	}
	restore := changedView(t, store, "stored_visit_segments", "now64(3, 'UTC') AS as_of", "toDateTime64('2400-01-01 00:00:00', 3, 'UTC') AS as_of")
	defer restore()
	const later = "SELECT sumIf(seconds, segment = 'ci'), round(sum(seconds), 3) = round(any(visit_seconds), 3), " +
		"toString(max(arrayMax(arrayMap(s -> s.2, spans)))) FROM events.stage_visit_segments(project = 'TL', issue_key = 'TL-88') WHERE notEmpty(spans)"
	if got, want := timelineRows(t, store, later), "900\t1\t2400-01-01 00:00:00.000"; got != want {
		t.Errorf("TL-88's open visit read at 2400-01-01: got %q, want %q", got, want)
	}
}

// A public issue's visit segments are left out once a pull request of a private repository is
// credited to it, whichever of the three refreshes has run: PUB-1's tester visit, 10:00 to 10:30, is
// stored and cut with no pull request; then secret/repo#2, a private project's repository, is
// credited to PUB-1 with a job of 10:05 to 10:15 on its head, and only the CI refresh runs.
// legion_reader reads no segment of PUB-1, as the live rule over the current credits read none; and
// none after the segment refresh cuts the new CI row, nor after the timeline refresh and the next
// cut either. The review of #12679 found the stored view giving the visit 900 s of the private
// repository's CI, its private count read from the timeline row's older credits.
func TestPublicSegmentsHideAPrivateCreditWhicheverRefreshRunsFirst(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PUB", EventID: 100, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}},
		{Project: "SECRET", EventID: 100, Visibility: model.ProjectPrivate, Repositories: []string{"secret/repo"}}}); err != nil {
		t.Fatal(err)
	}
	admin := store.Client(telemetrytest.Admin)
	exec := func(statement string) {
		t.Helper()
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at) VALUES
(1, 'issue.created', 'PUB', 'PUB-1', 'user', 'ann@example.com', '2026-12-20 09:00:00', '{"key":"PUB-1","status":"in_progress","labels":["type:proof"],"created_at":"2026-12-20T09:00:00Z"}', now64(3))`)
	exec(`INSERT INTO events.dispatch_records (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at) VALUES
(2, 'step.recorded', 'PUB', 'PUB-1', 'session', 'legion-daemon:PUB', '2026-12-20 10:30:00', '{"id":"a","kind":"step","role":"tester","started_at":"2026-12-20T10:00:00Z","ended_at":"2026-12-20T10:30:00Z","session":"ses_a","attempt":1,"result":"passed"}', now64(3))`)
	refreshTimeline(t, store)
	refreshCI(t, store)
	refreshSegments(t, store)
	const public = "SELECT segment, seconds FROM events.stage_visit_segments_public WHERE project = 'PUB' AND issue_key = 'PUB-1' ORDER BY segment"
	if got, want := store.Query(t, telemetrytest.Reader, public), "ci\t0\nmerge_queue\t0\nother\t1800\nspec_lock\t0"; got != want {
		t.Fatalf("PUB-1's public segments before the credit: got %q, want %q", got, want)
	}

	exec(`INSERT INTO events.pull_request_credit_events (project, event_id, issued_at, repo, number, to_issue, written_at) VALUES
('PUB', 11, '2026-12-20 09:00:00', 'secret/repo', 2, 'PUB-1', now64(3))`)
	exec(`INSERT INTO events.pull_request_head_events (repository, number, fact_key, head_sha, received_at) VALUES
('secret/repo', 2, 'private-pr2', 'head-private', '2026-12-20 09:00:00')`)
	exec(`INSERT INTO events.ci_jobs_by_head (repository, head_sha, job_id, run_id, run_attempt, action_rank, status, conclusion, name, runner_name, created_at, started_at, completed_at, received_at) VALUES
('secret/repo', 'head-private', 992, 100, 1, 4, 'completed', 'success', 'private-unit', 'runner', '2026-12-20 10:00:00', '2026-12-20 10:05:00', '2026-12-20 10:15:00', now64(3))`)
	refreshCI(t, store)
	if got := timelineRows(t, store, "SELECT DISTINCT private_repo_count FROM events.stage_visit_segments(project = 'PUB', issue_key = 'PUB-1')"); got != "1" {
		t.Errorf("Dispatch's segments of PUB-1 count %q private repositories, want 1: secret/repo#2 is credited to it", got)
	}
	if got := store.Query(t, telemetrytest.Reader, public); got != "" {
		t.Errorf("legion_reader reads PUB-1's segments once a private repository's pull request is credited to it, after the CI refresh alone:\n%s", got)
	}
	refreshSegments(t, store)
	if got := store.Query(t, telemetrytest.Reader, public); got != "" {
		t.Errorf("legion_reader reads PUB-1's segments after the CI refresh and the segment refresh:\n%s", got)
	}
	refreshTimeline(t, store)
	refreshSegments(t, store)
	if got := store.Query(t, telemetrytest.Reader, public); got != "" {
		t.Errorf("legion_reader reads PUB-1's segments after all three refreshes:\n%s", got)
	}
}
