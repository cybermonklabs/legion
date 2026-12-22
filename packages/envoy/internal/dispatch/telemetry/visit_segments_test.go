package telemetry_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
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

	const public = "SELECT count() FROM events.stage_visit_segments_public(project = 'TL', issue_key = 'TL-81')"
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
}
