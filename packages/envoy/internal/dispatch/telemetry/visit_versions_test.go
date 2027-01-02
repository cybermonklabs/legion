package telemetry_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const versionsQuery = "SELECT stage, visit, start_record, workflow_version, base, version_source, missing_reason " +
	"FROM events.stage_visit_versions WHERE project = 'TL' AND issue_key = '%s' ORDER BY started_at, vid"

func TestTelemetryVisibilityAndDeliveryReads(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	runStoreCases(t, store,
		storeCase{"TestEachVisitNamesItsWorkflowVersion", eachVisitNamesItsWorkflowVersion},
		storeCase{"TestACheckRunCountsAsNoVisitOfItsStage", aCheckRunCountsAsNoVisitOfItsStage},
		storeCase{"TestGitHubCIReceiptsStayOutOfDeliveryAndCIFacts", githubCIReceiptsStayOutOfDeliveryAndCIFacts},
		storeCase{"TestGithubRefusedHourlyGivesTheRowsOfOneInstantWhicheverViewReadsTheClockFirst", githubRefusedHourlyUsesOneInstant},
		storeCase{"TestIssueFactsKeepARepairCommentWhole", issueFactsKeepARepairCommentWhole},
		storeCase{"TestTwoRepositoriesOfOneNameReadAsTwo", twoRepositoriesOfOneNameReadAsTwo},
	)
}

func eachVisitNamesItsWorkflowVersion(t *testing.T, store *telemetrytest.Store) {
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-14T" + hm + ":00Z" }
	spec, proof := []string{"type:spec-change"}, []string{"type:proof"}
	f.issue("TL-71", "issue.created", d("08:00"), d("08:00"), "todo", spec, []string{}, "")
	f.comment("TL-71", d("08:10"), farm, "Stage started: implementer tl-71-implementer\nSession: ses_i71\nModel: model-a\n"+
		"Role files: aaaa1111aaaa\nBase: bbbb2222bbbb")
	f.comment("TL-71", d("09:00"), farm, "Stage ended: tl-71-implementer, exit 0")
	f.comment("TL-71", d("09:10"), farm, "Stage started: tester tl-71-tester\nSession: ses_t71\nModel: model-a\nRole files: cccc3333cccc\nBase: ")
	f.comment("TL-71", d("09:40"), farm, "Stage ended: tl-71-tester, exit 0")
	f.comment("TL-71", d("09:50"), farm, "Stage started: reviewer tl-71-reviewer\nSession: ses_r71\nModel: model-a")
	f.comment("TL-71", d("10:20"), farm, "Stage ended: tl-71-reviewer, exit 0")
	f.comment("TL-71", d("10:30"), farm, "Stage started: architect tl-71-architect\nSession: ses_a71\nModel: model-a\nRole files: \nBase: bbbb2222bbbb")
	f.comment("TL-71", d("10:40"), farm, "Stage started: merger tl-71-merger\nSession: ses_m71\nModel: model-a\nRole files: dddd4444dddd")
	f.comment("TL-71", d("10:50"), farm, "Stage ended: tl-71-merger, exit 0")
	f.issue("TL-72", "issue.created", d("11:00"), d("11:00"), "todo", proof, []string{}, "")
	f.record("TL-72", d("11:40"), map[string]any{"id": "step-71", "kind": "step", "role": "implementer", "started_at": d("11:05"),
		"ended_at": d("11:40"), "result": "passed", "session": "ses_i72", "attempt": 1})
	f.send(store)
	refreshTimeline(t, store)

	wantFarm := strings.Join([]string{
		"implementer\t1\tstage_started\taaaa1111aaaa\tbbbb2222bbbb\trole_files\t",
		"tester\t1\tstage_started\tcccc3333cccc\t\tmissing\tits Stage started comment has an empty Base line",
		"reviewer\t1\tstage_started\t\t\tmissing\tits Stage started comment has no Role files line and no Base line",
		"architect\t1\tstage_started\t\tbbbb2222bbbb\tmissing\tits Stage started comment has an empty Role files line",
		"merger\t1\tstage_started\tdddd4444dddd\t\tmissing\tits Stage started comment has no Base line",
	}, "\n")
	if got := timelineRows(t, store, on(versionsQuery, "TL-71")); got != wantFarm {
		t.Errorf("events.stage_visit_versions of TL-71:\n got %s\nwant %s", got, wantFarm)
	}
	const wantStep = "implementer\t1\tstep\t\t\tmissing\tno record of the visit names the role files"
	if got := timelineRows(t, store, on(versionsQuery, "TL-72")); got != wantStep {
		t.Errorf("events.stage_visit_versions of TL-72: got %q, want %q", got, wantStep)
	}

	visits := on(versionsQuery, "TL-71")
	if got := changedVersionsRows(t, store, visits, `extract(body, '(?m)^Role files:[ \\t]*(\\S*)')`, `extract(body, '(?m)^Base:[ \\t]*(\\S*)')`); got == wantFarm {
		t.Errorf("control: events.stage_visit_versions that reads the Base line as the version still gives TL-71's versions")
	}
	if got := changedVersionsRows(t, store, visits, "s.vid != '' AND role_gap = '' AND base_gap = ''", "s.vid != '' AND role_gap = ''"); got == wantFarm {
		t.Errorf("control: events.stage_visit_versions that takes a visit with no Base commit as complete still gives TL-71's versions")
	}

	const public = "SELECT count() FROM events.stage_visit_versions_public WHERE project = 'TL'"
	if got := store.Query(t, telemetrytest.Reader, public); got != "0" {
		t.Errorf("legion_reader reads %s visits of TL before TL is marked public, want none", got)
	}
	if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events.stage_visit_versions"); !eventstoreaccess.IsCode(err, accessDenied) {
		t.Errorf("legion_reader reading events.stage_visit_versions = %v, want ACCESS_DENIED", err)
	}
	f = newTimelineFixture(t)
	f.event = 90000
	f.dispatch("", "project.access_changed", d("12:00"), person, map[string]any{"visibility": "public"})
	f.send(store)
	if got := store.Query(t, telemetrytest.Reader, public); got != "6" {
		t.Errorf("control: legion_reader reads %s visits of TL once a stream event marks TL public, want its 6", got)
	}
}

func aCheckRunCountsAsNoVisitOfItsStage(t *testing.T, store *telemetrytest.Store) {
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-16T" + hm + ":00Z" }
	f.dispatch("", "project.access_changed", d("07:00"), person, map[string]any{"visibility": "public"})
	f.issue("TL-73", "issue.created", d("08:00"), d("08:00"), "todo", []string{"type:proof"}, []string{}, "")
	f.record("TL-73", d("08:40"), map[string]any{"id": "step-73a", "kind": "step", "role": "tester", "started_at": d("08:10"),
		"ended_at": d("08:40"), "result": "passed", "session": "ses_t73", "attempt": 1})
	f.result("TL-73", "TL-73", d("08:20"), "ses_t73", "tester", "unit", "aaaaaaaa", "pass")
	f.result("TL-73", "TL-73", d("09:00"), "ses_t73", "tester", "unit", "bbbbbbbb", "pass")
	f.result("TL-73", "TL-73", d("09:10"), "ses_t73", "tester", "unit", "cccccccc", "fail")
	f.record("TL-73", d("09:50"), map[string]any{"id": "step-73b", "kind": "step", "role": "tester", "started_at": d("09:30"),
		"ended_at": d("09:50"), "result": "passed", "session": "ses_t73b", "attempt": 2})
	f.result("TL-73", "TL-73", d("10:00"), "ses_r73", "reviewer", "unit", "cccccccc", "pass")
	f.send(store)
	refreshTimeline(t, store)

	const (
		figures   = "SELECT stage, visits, open_visits, minutes, repeat_visits, repeat_minutes, send_backs FROM events.issue_stage_figures%s WHERE project = 'TL' AND issue_key = 'TL-73' ORDER BY stage"
		versions  = "SELECT stage, visit, vid, missing_reason FROM events.stage_visit_versions%s WHERE project = 'TL' AND issue_key = 'TL-73' ORDER BY stage, vid"
		checkRuns = "SELECT stage, visit, formatDateTime(ended_at, '%H:%i'), arrayMap(c -> (c.commit, c.verdict), checks) FROM events.stage_visits%s " +
			"WHERE project = 'TL' AND issue_key = 'TL-73' AND startsWith(vid, 'check/') ORDER BY ended_at"
		noVersion = "no record of the visit names the role files"
	)
	wantFigures := "tester\t2\t0\t50\t1\t20\t0"
	wantVersions := "tester\t1\tstep/step-73a\t" + noVersion + "\ntester\t2\tstep/step-73b\t" + noVersion
	wantRuns := "tester\t1\t09:00\t[('bbbbbbbb','pass')]\ntester\t2\t09:10\t[('cccccccc','fail')]\nreviewer\t1\t10:00\t[('cccccccc','pass')]"
	for _, read := range []struct{ what, query, want string }{
		{"events.issue_stage_figures", figures, wantFigures},
		{"events.stage_visit_versions", versions, wantVersions},
		{"events.stage_visits' check runs", checkRuns, wantRuns},
	} {
		if got := timelineRows(t, store, strings.Replace(read.query, "%s", "", 1)); got != read.want {
			t.Errorf("%s of TL-73:\n got %q\nwant %q", read.what, got, read.want)
		}
		if got := store.Query(t, telemetrytest.Reader, strings.Replace(read.query, "%s", "_public", 1)); got != read.want {
			t.Errorf("%s of TL-73, as legion_reader reads them in the public view:\n got %q\nwant %q", read.what, got, read.want)
		}
	}

	restore := changedView(t, store, "issue_stage_figures", "NOT startsWith(v.vid, 'check/')", "1")
	if got, want := timelineRows(t, store, strings.Replace(figures, "%s", "", 1)), "reviewer\t1\t0\t0\t0\t0\t0\ntester\t4\t0\t50\t2\t20\t0"; got != want {
		t.Errorf("control: events.issue_stage_figures that counts check runs gives TL-73\n got %q\nwant %q", got, want)
	}
	restore()
	if got, want := strings.Count(changedVersionsRows(t, store, strings.Replace(versions, "%s", "", 1), "NOT startsWith(x.vid, 'check/')", "1"), "check/"), 3; got != want {
		t.Errorf("control: events.stage_visit_versions that counts check runs gives %d of them for TL-73, want %d", got, want)
	}
}

func changedVersionsRows(t *testing.T, store *telemetrytest.Store, query, old, new string) string {
	t.Helper()
	restore := changedView(t, store, "stage_visit_versions", old, new)
	defer restore()
	return timelineRows(t, store, query)
}
