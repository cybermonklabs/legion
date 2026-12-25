package telemetry_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

func stageVisit(t *testing.T, stage string, number int, started, ended string) map[string]any {
	t.Helper()
	parse := func(when string) time.Time {
		t.Helper()
		parsed, err := time.ParseInLocation("2006-01-02 15:04:05.000", when, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	element := map[string]any{"issue_type": "feature", "stage": stage, "visit": number, "started_at": started}
	if ended == "" {
		element["open"] = 1
	} else {
		element["ended_at"], element["minutes"] = ended, parse(ended).Sub(parse(started)).Minutes()
	}
	return element
}

// A stage's minutes in events.issue_stage_figures count each instant of the stage once, against a
// hand count of stored visits: SM-1's implementer visits overlap by an hour (180 minutes, not 240);
// SM-2's tester visits do not overlap and add up (90); SM-3's second reviewer visit lies inside its
// first and adds nothing (240), and its open third visit adds none; SM-4's implementer and tester
// overlap, and each stage counts the overlap (120 each); SM-5 has LINUX-2281's shape in the week of
// 2026-12-21, two implementer visits of 400 and 550.8832 minutes that overlap by 159.4786 (2.66 h),
// 791.4046 minutes, as Dispatch's step runs sum them, not the 950.8832 the views read. A repeat
// visit's minutes are what it adds to the first visit. Each check has a control that fails it: the
// visits' sum as the view read it before (overlap, inside, LINUX-2281's shape), the span from the
// first start to the last end (no overlap), and one union of every stage of the issue (two stages).
func TestAStagesMinutesCountEachOfItsInstantsOnce(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	rows := map[string][]map[string]any{
		"SM-1": {
			stageVisit(t, "implementer", 1, "2026-12-21 08:00:00.000", "2026-12-21 10:00:00.000"),
			stageVisit(t, "implementer", 2, "2026-12-21 09:00:00.000", "2026-12-21 11:00:00.000"),
		},
		"SM-2": {
			stageVisit(t, "tester", 1, "2026-12-21 08:00:00.000", "2026-12-21 09:00:00.000"),
			stageVisit(t, "tester", 2, "2026-12-21 10:00:00.000", "2026-12-21 10:30:00.000"),
		},
		"SM-3": {
			stageVisit(t, "reviewer", 1, "2026-12-21 08:00:00.000", "2026-12-21 12:00:00.000"),
			stageVisit(t, "reviewer", 2, "2026-12-21 09:00:00.000", "2026-12-21 10:00:00.000"),
			stageVisit(t, "reviewer", 3, "2026-12-21 11:00:00.000", ""),
		},
		"SM-4": {
			stageVisit(t, "implementer", 1, "2026-12-21 08:00:00.000", "2026-12-21 10:00:00.000"),
			stageVisit(t, "tester", 1, "2026-12-21 09:00:00.000", "2026-12-21 11:00:00.000"),
		},
		"SM-5": {
			stageVisit(t, "implementer", 1, "2026-12-23 23:57:29.951", "2026-12-24 06:37:29.951"),
			stageVisit(t, "implementer", 2, "2026-12-24 03:58:01.235", "2026-12-24 13:08:54.227"),
		},
	}
	var stored strings.Builder
	for _, issue := range slices.Sorted(maps.Keys(rows)) {
		line, err := json.Marshal(map[string]any{"project": "SM", "issue_key": issue, "visits": rows[issue], "computed_at": "2026-12-24 14:00:00.000"})
		if err != nil {
			t.Fatal(err)
		}
		stored.Write(line)
		stored.WriteByte('\n')
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.issue_timeline_rows (project, issue_key, visits, computed_at) FORMAT JSONEachRow\n"+stored.String()); err != nil {
		t.Fatal(err)
	}

	const query = "SELECT issue_key, stage, visits, open_visits, round(minutes, 4), repeat_visits, round(repeat_minutes, 4) " +
		"FROM events.issue_stage_figures WHERE project = 'SM' ORDER BY issue_key, stage"
	const added = "greatest(x.2 - greatest(x.1, acc.2), toInt64(0))"
	sum := []string{added, "(x.2 - x.1)"}
	checks := []struct {
		what, row, control string
		replacements       []string
	}{
		{"two overlapping visits count their overlap once", "SM-1\timplementer\t2\t0\t180\t1\t60", "the visits' sum", sum},
		{"two visits that do not overlap add up", "SM-2\ttester\t2\t0\t90\t1\t30", "the span from the first start to the last end",
			[]string{"greatest(x.1, acc.2)", "if(acc.2 = 0, x.1, acc.2)"}},
		{"a visit inside another adds nothing", "SM-3\treviewer\t3\t1\t240\t2\t0", "the visits' sum", sum},
		{"overlapping visits of two stages count in each stage", "SM-4\timplementer\t1\t0\t120\t0\t0", "one union of the issue's stages",
			[]string{"v.stage AS stage", "'every stage' AS stage"}},
		{"overlapping visits of two stages count in each stage", "SM-4\ttester\t1\t0\t120\t0\t0", "one union of the issue's stages",
			[]string{"v.stage AS stage", "'every stage' AS stage"}},
		{"LINUX-2281's implementer reads its step runs' 791.4 minutes", "SM-5\timplementer\t2\t0\t791.4046\t1\t391.4046", "the visits' sum", sum},
	}
	got := strings.Split(timelineRows(t, store, query), "\n")
	for _, check := range checks {
		if !slices.Contains(got, check.row) {
			t.Errorf("%s: events.issue_stage_figures gives\n%s\nwant the row %q", check.what, strings.Join(got, "\n"), check.row)
		}
	}
	if len(got) != len(checks) {
		t.Errorf("events.issue_stage_figures gives %d rows of SM, want %d:\n%s", len(got), len(checks), strings.Join(got, "\n"))
	}
	for _, check := range checks {
		restore := changedView(t, store, "issue_stage_figures", check.replacements...)
		if controlled := strings.Split(timelineRows(t, store, query), "\n"); slices.Contains(controlled, check.row) {
			t.Errorf("control: events.issue_stage_figures as %s still gives %q (%s)", check.control, check.row, check.what)
		}
		restore()
	}
}
