package main

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func judgedSummary(t *testing.T, dir string, sum summary) (report, string) {
	t.Helper()
	writeJudgeStepJSON(t, dir, summaryFileName, sum)
	readAssembledInput(t, dir)
	in, run, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	rep := reportOf(in, run, runJudgeMeasures(in))
	return rep, renderReportMarkdown(rep)
}

func judgeStep(t *testing.T, dir string, flags ...string) (report, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code, _ := runLoadgen(append([]string{"judge", "-step", dir}, flags...), &stdout, &stderr)
	b, err := os.ReadFile(filepath.Join(dir, reportFile))
	if err != nil {
		t.Fatalf("loadgen judge exits %d, having judged nothing: %s", code, &stderr)
	}
	var rep report
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	md, err := os.ReadFile(filepath.Join(dir, reportMarkdownFile))
	if err != nil {
		t.Fatal(err)
	}
	return rep, string(md), code
}

func judgedMixLine(t *testing.T, change func(*mixRecord)) (report, string) {
	t.Helper()
	dir := judgeInputFixture(t)
	b, err := os.ReadFile(filepath.Join(dir, summaryFileName))
	if err != nil {
		t.Fatal(err)
	}
	var sum summary
	if err := json.Unmarshal(b, &sum); err != nil {
		t.Fatal(err)
	}
	sum.Mix.MixMode = mixModeOriginal
	change(sum.Mix)
	rep, md := judgedSummary(t, dir, sum)
	for l := range strings.SplitSeq(md, "\n") {
		if strings.HasPrefix(l, "Mix mode ") {
			return rep, l
		}
	}
	t.Fatalf("REPORT.md has no mix line:\n%s", md)
	return rep, ""
}

// TestTheReportNamesTheShareOfThePollsWithAnAnswer: on a copy whose sessions nobody wrote to lately no poll finds an answer,
// whatever share the list asks for, and the report must not give the list's share as the run's.
func TestTheReportNamesTheShareOfThePollsWithAnAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		polls *mixItemPolls
		says  string
	}{
		{"sessions with and without an answer", &mixItemPolls{AnsweredShare: 0.5424, AnsweredSessions: 300, EmptySessions: 900}, "The run sent 54.2% of its own for the 300 of its 1200 sessions that people wrote to in the 72 hours"},
		{"no session with an answer", &mixItemPolls{AnsweredShare: 0.5424, EmptySessions: 1200}, "The run sent 0.0% of its own for the 0 of its 1200 sessions"},
		{"no session without one", &mixItemPolls{AnsweredShare: 0.5424, AnsweredSessions: 1200}, "The run sent 100.0% of its own for the 1200 of its 1200 sessions"},
		{"a run without the share", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rep, _ := judgedMixLine(t, func(m *mixRecord) { m.ItemPolls = tc.polls })
			md := renderReportMarkdown(rep)
			if tc.polls == nil {
				if strings.Contains(md, "Answers polls: ") {
					t.Error("REPORT.md names the answers polls of a run whose list held no share")
				}
				return
			}
			if !strings.Contains(md, "Answers polls: 54.2% of production's in the replayed hour found an answer. "+tc.says) {
				t.Errorf("REPORT.md does not say %q", tc.says)
			}
		})
	}
}

// TestTheReportNamesItsWindow: REPORT.md's head gives the start, the end and the length of the window that the run was
// judged in, so that a reader of the servers' own logs cuts them at the same times.
func TestTheReportNamesItsWindow(t *testing.T) {
	t.Parallel()
	rep, _ := judgedMixLine(t, func(*mixRecord) {})
	md := renderReportMarkdown(rep)
	window := rep.Run.Window
	want := "Window " + window.From.Format(time.RFC3339Nano) + " to " + window.To.Format(time.RFC3339Nano) + ", " + window.To.Sub(window.From).String() + " long"
	if !window.To.After(window.From) || !strings.Contains(md, want) {
		t.Errorf("REPORT.md does not say %q:\n%s", want, md[:min(len(md), 600)])
	}
}

// TestTheMixLineNamesTheDayTheUploadSizesAreOf: REPORT.md's mix line and report.json's run name
// how many uploads the run's upload sizes are drawn from, the window they are dated in on the copy
// and the reason for that day. A summary from before the reason was recorded still names the
// window, and one that read no upload names nothing.
func TestTheMixLineNamesTheDayTheUploadSizesAreOf(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC)
	uploads := mixUploadCounts{Of: mixUploadsOfLastFullDay, DayFrom: from, DayTo: from.Add(24 * time.Hour), DayFiles: 417, DayBytes: 5190,
		Why: "the last full day of the copy is 2026-11-30"}
	window := []string{"417 uploads", "2026-12-01T06:00:00Z", "2026-12-02T06:00:00Z"}
	rep, line := judgedMixLine(t, func(m *mixRecord) { m.Uploads = uploads })
	if rep.Run.Uploads == nil || *rep.Run.Uploads != uploads {
		t.Errorf("report.json's run names the uploads %+v, want %+v", rep.Run.Uploads, uploads)
	}
	for _, want := range append(slices.Clone(window), uploads.Why) {
		if !strings.Contains(line, want) {
			t.Errorf("REPORT.md's mix line does not say %q: %s", want, line)
		}
	}
	old := uploads
	old.Of, old.Why = mixUploadsOfDay, ""
	_, line = judgedMixLine(t, func(m *mixRecord) { m.Uploads = old })
	for _, want := range window {
		if !strings.Contains(line, want) {
			t.Errorf("for a summary that gives no reason, REPORT.md's mix line does not say %q: %s", want, line)
		}
	}
	none := uploads
	none.DayFiles, none.DayBytes = 0, 0
	if rep, line := judgedMixLine(t, func(m *mixRecord) { m.Uploads = none }); rep.Run.Uploads != nil || strings.Contains(line, "upload") {
		t.Errorf("a summary that read no upload gives report.json's %+v and the mix line %q, want neither naming a day", rep.Run.Uploads, line)
	}
}

// TestTheReportGivesEachOneProjectLineItsOwnTimes: report.json gives each one-project line its count,
// its p50, p95 and p99 against the writes' 500 ms and 2 s and its refusals, beside the mix's
// entries, and names the project; REPORT.md says above its lines that the run decides
// nothing about the load at ten times. A line that the replay sent short has no times. A summary.json
// of a run with no such line, as an older run wrote it, has none of these.
func TestTheReportGivesEachOneProjectLineItsOwnTimes(t *testing.T) {
	t.Parallel()
	const creates, moves = "POST /api/v1/issues one-project", "PATCH /api/v1/issues/{key} board-move"
	judged := func(edit func(*summary)) (report, string) {
		dir := judgeInputFixture(t)
		b, err := os.ReadFile(filepath.Join(dir, summaryFileName))
		if err != nil {
			t.Fatal(err)
		}
		var sum summary
		if err := json.Unmarshal(b, &sum); err != nil {
			t.Fatal(err)
		}
		edit(&sum)
		return judgedSummary(t, dir, sum)
	}
	lined := func(sum *summary) {
		one := &mixOneProject{Project: "FIXT", Source: mixOneProjectMostCreates, Creates: 90, OpenIssues: new(41)}
		sum.Mix.OneProject = one
		sum.Mix.Changes = []mixChange{{Text: "add POST /api/v1/issues like POST /api/v1/issues one-project per-hour=2570", Op: "add", PerHour: 2570, Source: "POST /api/v1/issues", Target: creates, OneProject: one},
			{Text: "add PATCH /api/v1/issues/{key} like PATCH /api/v1/issues/{key} one-project per-hour=2020", Op: "add", PerHour: 2020, Source: "PATCH /api/v1/issues/{key}", Target: moves, OneProject: one}}
		sum.Mix.Entries = append(sum.Mix.Entries,
			mixEntryRecord{Name: creates, Project: "FIXT", Method: "POST", Route: "/api/v1/issues", PerSecond: 0.7, RequestsPerDay: 500, Offered: 1285, Sent: 1285, Answered: 1285,
				LatencyMs: stat{N: 1285, P50: 120, P95: 400, P99: 2500, Max: 2600}},
			mixEntryRecord{Name: moves, Project: "FIXT", Method: "PATCH", Route: "/api/v1/issues/{key}", PerSecond: 0.6, RequestsPerDay: 500, Offered: 1010, Sent: 1010, Answered: 1009,
				LatencyMs: stat{N: 1010, P50: 90, P95: 600, P99: 1900, Max: 1950}})
		sum.Requests.Routes = map[string]routeSummary{moves: {Codes: map[string]int{"409 RANK_CONTENDED": 3, "503 OVERLOADED": 1}}}
	}
	rep, md := judged(lined)
	for _, c := range []struct {
		id    string
		value float64
		state measureState
	}{
		{"replay." + creates + ".p50", 0.12, ""}, {"replay." + creates + ".p95", 0.4, measurePass}, {"replay." + creates + ".p99", 2.5, measureFail},
		{"replay." + creates + ".answered", 1285, ""}, {"replay." + creates + ".refused", 0, ""},
		{"replay." + moves + ".p50", 0.09, ""}, {"replay." + moves + ".p95", 0.6, measureFail}, {"replay." + moves + ".p99", 1.9, measurePass},
		{"replay." + moves + ".answered", 1009, ""}, {"replay." + moves + ".refused", 3, ""},
	} {
		m := measureByID(t, rep.Measures, c.id)
		if m.Value == nil || math.Abs(*m.Value-c.value) > 1e-9 || m.Gated != (c.state != "") || c.state != "" && m.State != c.state {
			t.Errorf("%s is %+v, want %g and the state %q", c.id, m, c.value, c.state)
		}
	}
	for _, route := range []string{"POST /api/v1/issues", "PATCH /api/v1/issues/{key}"} {
		measureByID(t, rep.Measures, "route."+route+".p95")
	}
	if m := measureByID(t, rep.Measures, measureLoadOneProject); m.State != measureUnmeasured || !m.Gated {
		t.Errorf("the run's line is %+v, want no verdict", m)
	}
	if one := rep.Run.OneProject; one == nil || one.Project != "FIXT" || one.Creates != 90 || one.OpenIssues == nil || *one.OpenIssues != 41 {
		t.Errorf("report.json's run.one_project is %+v, want FIXT", one)
	}
	if !strings.Contains(md, oneProjectVerdict("FIXT")) {
		t.Error("REPORT.md does not say that the extra requests to FIXT decide nothing at ten times")
	}
	short, _ := judged(func(sum *summary) {
		lined(sum)
		sum.Mix.Entries[len(sum.Mix.Entries)-1].Sent = 500
		sum.Mix.Unmeasured, sum.Mix.UnmeasuredEntries = true, []string{moves}
	})
	for _, quantile := range []string{".p50", ".p95", ".p99"} {
		if m := measureByID(t, short.Measures, "replay."+moves+quantile); m.State != measureUnmeasured || m.Value != nil {
			t.Errorf("of a line sent short, %s is %+v, want it unmeasured", m.ID, m)
		}
		if m := measureByID(t, short.Measures, "replay."+creates+quantile); m.Value == nil {
			t.Errorf("beside a line sent short, %s is %+v, want its value", m.ID, m)
		}
	}
	older, md := judged(func(*summary) {})
	for _, m := range older.Measures {
		if m.ID == measureLoadOneProject || m.ID == "replay."+issueReadPlanned.Name+".p95" || m.ID == "replay."+issueReadPlanned.Name+".refused" {
			t.Errorf("a run with no one-project line reports %+v", m)
		}
	}
	if older.Run.OneProject != nil || strings.Contains(md, "extra requests to the one project") {
		t.Errorf("a run with no one-project line names the project %+v", older.Run.OneProject)
	}
}
