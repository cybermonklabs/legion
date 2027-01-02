package main

import (
	"bytes"
	"io"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestAStepAtTheMeanRateSendsItsHoursMeanForItsWholeWindow: from a capture and from a load by agents,
// a window longer than the hour is planned at the requests of the mix's one hour, times the file's
// multiple and the share, each minute alike. A load by agents that names a schedule is refused
// without it as before where the flag is not given, and the flag is refused beside a schedule.
//
//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestAStepAtTheMeanRateSendsItsHoursMeanForItsWholeWindow(t *testing.T) {
	const minutes = 90
	agents := agentsMixFile(t)
	doc := readTestJSON[mixDocument](t, agents)
	planned, err := doc.plannedRoutes(nil, 0.5)
	if err != nil {
		t.Fatal(err)
	}
	ofAgents := map[string]float64{}
	for _, r := range planned {
		if r.PerSecond > 0 {
			ofAgents[mixEntryName(r.Method, r.Route, "")] = r.PerSecond
		}
	}
	byAgents := []string{"-mix", agents, "-rate-multiple", "190.75", "-session-multiple", "190.75", "-share", "0.5"}
	capture := []string{"-mix", mixFixtureFile, "-mix-hour", "22", "-rate-multiple", "10", "-session-multiple", "10"}
	plan := func(args []string, more ...string) (mixPlanCounts, error) {
		return mixReplayPlanOf(slices.Concat([]string{"-source", "mix", "-copy", copyFixtureFile, "-duration", "90m"}, args, more))
	}
	for name, tc := range map[string]struct {
		args      []string
		perSecond map[string]float64
		words     string
	}{
		"a capture": {capture, map[string]float64{"GET /api/v1/issues/{key}/events": 50000.0 / 3600, "GET /api/v1/search": 5000.0 / 3600, "POST /api/v1/issues": 100.0 / 3600},
			"sent at the mean rate of the hour from 2026-11-30T22:00:00Z, at a rate multiple of 10, and without a schedule"},
		"a load by agents": {byAgents, ofAgents,
			"sent at the mean rate of the hour from 2026-11-30T22:00:00Z, at a rate multiple of 190.75 and a share of 0.5, and without a schedule"},
	} {
		p, err := plan(tc.args, "-mean-rate")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for route, want := range tc.perSecond {
			e := planEntry(t, p, route)
			if !within(e.PerSecond, want, 1e-9*want) {
				t.Errorf("%s: %s is planned at %g a second, want the hour's mean %g", name, route, e.PerSecond, want)
			}
			if count := want * minutes * 60; math.Abs(float64(e.Offered)-count) > 5*math.Sqrt(count)+5 {
				t.Errorf("%s: %s offers %d in %d minutes, want its rate times its seconds, %.0f", name, route, e.Offered, minutes, count)
			}
		}
		if p.Schedule == nil || p.Schedule.MeanRate != tc.words || p.Schedule.Name != "" || len(p.Schedule.Minutes) != minutes {
			t.Fatalf("%s: the plan's schedule is %+v, want %d minutes and the words %q", name, p.Schedule, minutes, tc.words)
		}
		var offered int64
		for i, m := range p.Schedule.Minutes {
			offered += m.Offered
			if m.Minute != i || m.Factor != 1 || m.Seconds != 60 {
				t.Errorf("%s: minute %d is %+v, want 60 s at factor 1", name, i, m)
			}
		}
		if offered != int64(p.Offered+p.Polls) {
			t.Errorf("%s: the minutes offer %d requests, and the plan %d", name, offered, p.Offered+p.Polls)
		}
	}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"a load by agents with neither":           {byAgents, "-schedule is required"},
		"beside the schedule":                     {slices.Concat(byAgents, []string{"-mean-rate", "-duration", "3m", "-schedule", mixScheduleFixture}), "-mean-rate cannot be used with -schedule"},
		"a capture beside a schedule":             {slices.Concat(capture, []string{"-mean-rate", "-duration", "3m", "-schedule", mixScheduleFixture}), "-mean-rate cannot be used with -schedule"},
		"in the phase before the window":          {slices.Concat(capture, []string{"-mean-rate", "-phase-copies", "1"}), "-mean-rate cannot be used with -phase-copies"},
		"at the mean of the day":                  {slices.Concat(capture, []string{"-mean-rate", "-mix-hour", "day"}), "-mean-rate cannot be used with -mix-hour day"},
		"at another multiple than the file's own": {slices.Concat(byAgents, []string{"-mean-rate", "-rate-multiple", "10"}), "give -rate-multiple 190.75"},
	} {
		if _, err := plan(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want a refusal holding %q", name, err, tc.want)
		}
	}
	if !slices.Contains(mixFlagNames(), "mean-rate") {
		t.Error("a run of another source takes -mean-rate")
	}
}

// TestAStepAtTheMeanRateIsNeverTheMeasuredHour: the run's record says in words that it had no schedule
// and counts each minute of its window, the report repeats both, and neither the judge at ten times
// nor the campaign's report takes the step for the measured hour.
func TestAStepAtTheMeanRateIsNeverTheMeasuredHour(t *testing.T) {
	t.Parallel()
	mr := newMixRun(mixTestSetup(t, mixReplayOptions{hour: "22", meanRate: true}), newLogger("test", io.Discard))
	start := winStart
	mr.scheduleWindow(start, start.Add(61*time.Minute))
	mr.scheduleLedger.minute(start).offered.Add(100)
	mr.scheduleLedger.minute(start).sent.Add(94)
	mr.scheduleLedger.minute(start.Add(time.Hour)).offered.Add(100)
	mr.scheduleLedger.minute(start.Add(time.Hour)).sent.Add(95)
	record := mr.recordedSchedule()
	if record == nil || len(record.Minutes) != 61 || record.Minutes[60].Offered != 100 || !record.Minutes[60].At.Equal(start.Add(time.Hour)) {
		t.Fatalf("the record is %+v, want the window's 61 minutes, the last with 100 offered", record)
	}

	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: &mixRecord{MixSHA256: "mixsha", CopySHA256: "copysha", CorpusMultiple: 10, RateMultiple: 1, SessionMultiple: 1, MixHour: "22",
		Entries: []mixEntryRecord{issueReadPlanned}, Schedule: record}})
	readAssembledInput(t, dir)
	in, run, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	words := "sent at the mean rate of the hour from 2026-11-30T22:00:00Z, at a rate multiple of 1, and without a schedule"
	md := renderReportMarkdown(judgeReport(in, run, runJudgeMeasures(in)))
	for _, want := range []string{"a step after the measured hour, " + words + ": it decides nothing about that hour", "The step was " + words + ".",
		"Minutes that sent under 0.95 of what they offered: 1 of 61."} {
		if !strings.Contains(md, want) {
			t.Errorf("REPORT.md lacks %q", want)
		}
	}
	sizing := sizingRunOf(in)
	if i := slices.IndexFunc(sizing.Conditions, func(c sizingCondition) bool { return c.Condition == sizingPeakHour }); i < 0 || sizing.Conditions[i].Met || !strings.Contains(sizing.Conditions[i].Detail, notPartOfThisStep) {
		t.Errorf("the sizing takes the step's window for the peak hour: %+v", sizing.Conditions)
	}

	var stdout, stderr bytes.Buffer
	if code, _ := runLoadgen([]string{"judge", "-step", dir, "-floors", floorsTenfold}, &stdout, &stderr); code != exitJudgeUsage || !strings.Contains(stderr.String(), "it is a step after that hour") {
		t.Errorf("the judge at ten times exits %d on the step, want it refused: %s", code, stderr.String())
	}
	window := reportWindow{From: start, To: start.Add(61 * time.Minute)}
	for name, spread := range map[string]*replaySpread{"a campaign with a schedule": {schedule: scheduleFixture(t)}, "a rehearsal with none": nil} {
		if why := spread.difference(record, window, copySourceSeed); !strings.Contains(why, words) {
			t.Errorf("%s takes the step for its measured hour: %q", name, why)
		}
	}
}
