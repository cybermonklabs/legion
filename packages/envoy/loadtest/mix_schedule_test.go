package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/testwait"
)

const mixScheduleFixture = "testdata/mix/schedule-2026-11-30T22.json"

func scheduleFixture(t *testing.T) *mixScheduleInput {
	t.Helper()
	s, err := readMixSchedule(mixScheduleFixture)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func writeScheduleFile(t *testing.T, d mixScheduleDocument) string {
	t.Helper()
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "schedule.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestMixFetchCountsEveryMinuteOfTheSchedule: -schedule-hours counts every request line of the
// hour by minute, a text line and a JSON line alike and each once, from one complete
// timestamp-only read, minutes outside every sample window included, and writes the 60 counts,
// their total, factors and busiest minute, and, with no week's file, that no minute was checked;
// a page it cannot read leaves no file, not even one an earlier run wrote, and a non-zero exit
// naming the hour; without the flag the outputs are as before.
//
//nolint:paralleltest // it sends on http.DefaultTransport (mixFetchCommand's client), whose idle connections another test's httptest.Server.Close closes.
func TestMixFetchCountsEveryMinuteOfTheSchedule(t *testing.T) {
	hour := time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC)
	counts := map[int]int64{0: 1, 7: 3, 46: 9, 59: 2}
	logging := &fakeLogging{maxPage: 2}
	jsonLine, err := os.ReadFile("testdata/requestlines/json/ws-doc.line.json")
	if err != nil {
		t.Fatal(err)
	}
	for minute, n := range counts {
		for i := range n {
			e := mixFixture(t, "issue-read")
			if i%2 == 1 {
				e.TextPayload, e.JSONPayload = "", jsonLine
			}
			e.Timestamp = hour.Add(time.Duration(minute)*time.Minute + time.Duration(i)*time.Second)
			for _, start := range mixSampleStarts(mixTestFrom) {
				if !e.Timestamp.Before(start) && e.Timestamp.Before(start.Add(mixSampleWindow)) {
					t.Fatalf("the line at %s is in the sample window at %s; the test needs every line outside them", e.Timestamp, start)
				}
			}
			logging.entries = append(logging.entries, e)
		}
	}
	run := runMixFetchAgainst(t, logging, "-schedule-hours", "22")
	if run.err != nil {
		t.Fatal(run.err)
	}
	if logging.timestampOnly != 8 {
		t.Errorf("%d timestamp-only page reads, want the hour's 8 pages of 2", logging.timestampOnly)
	}
	path := filepath.Join(run.dir, "schedule-2026-11-30T22.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc mixScheduleDocument
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"minutes_checked": false`) || len(doc.Filled) != 0 {
		t.Errorf("a schedule made with no week's file does not say that no minute was checked, or fills %+v", doc.Filled)
	}
	if doc.Schema != 1 || !doc.Hour.Equal(hour) || len(doc.Counts) != 60 || len(doc.Factors) != 60 || doc.Total != 15 || doc.Mean != 0.25 || doc.BusiestMinute != 46 {
		t.Fatalf("schedule %+v", doc)
	}
	if want := (mixScheduleSource{View: mixTestView, Filter: requestFilter + " " + timeFilter(hour, hour.Add(time.Hour)), PagesRead: 8, Lines: 15, Complete: true}); doc.Source != want {
		t.Errorf("source %+v, want %+v", doc.Source, want)
	}
	for minute := range 60 {
		if doc.Counts[minute] != counts[minute] || doc.Factors[minute] != float64(counts[minute])*4 {
			t.Errorf("minute %d: count %d, factor %g; want %d and %g", minute, doc.Counts[minute], doc.Factors[minute], counts[minute], float64(counts[minute])*4)
		}
	}
	if _, err := readMixSchedule(path); err != nil {
		t.Errorf("the replay refuses the schedule mix-fetch wrote: %v", err)
	}

	failing := &fakeLogging{entries: logging.entries, maxPage: logging.maxPage, fail: func(filter string, page int) bool {
		return filter == requestFilter+" "+timeFilter(hour, hour.Add(time.Hour)) && page == 3
	}}
	stale := t.TempDir()
	if err := os.WriteFile(filepath.Join(stale, filepath.Base(path)), b, 0o600); err != nil {
		t.Fatal(err)
	}
	failed := runMixFetchIn(t, stale, failing, "-schedule-hours", "22")
	if failed.err == nil || !strings.Contains(failed.err.Error(), "hour 2026-11-30T22:00:00Z") {
		t.Fatalf("with page 3 of the hour unread mix-fetch returned %v, want an error naming hour 2026-11-30T22:00:00Z", failed.err)
	}
	if _, err := os.Stat(filepath.Join(failed.dir, filepath.Base(path))); !os.IsNotExist(err) {
		t.Errorf("an hour with an unread page left %s, which an earlier run wrote (stat: %v)", filepath.Base(path), err)
	}
	if !failed.doc.Source.Complete || strings.Contains(failed.md, "schedule-") {
		t.Errorf("an unread schedule page changed the mix (complete %t) or named a schedule in MIX-2026-11-30.md", failed.doc.Source.Complete)
	}

	plain := runMixFetchAgainst(t, logging)
	if plain.err != nil {
		t.Fatal(plain.err)
	}
	if plain.json != run.json {
		t.Error("the schedule pass changed mix-2026-11-30.json")
	}
	line := "\n- Schedule `schedule-2026-11-30T22.json`: total 15; busiest minute 46, 9 requests; SHA-256 `" + sha256Hex(b) + "`.\n"
	if run.md != plain.md+line {
		t.Errorf("MIX-2026-11-30.md with the schedule is not the plain one plus %q:\n%s", line, run.md[max(0, len(run.md)-400):])
	}
	if files, err := filepath.Glob(filepath.Join(plain.dir, "schedule-*")); err != nil || len(files) != 0 {
		t.Errorf("without -schedule-hours mix-fetch wrote %v (%v)", files, err)
	}
}

// TestMixScheduleFillsOnlyTheMinutesThatAreOut: a minute that the week's file names, or whose
// lines the counter shows to be too few, takes a factor of exactly 1 and is named with its reasons
// and its count; that count changes no other minute's factor and never makes it the busiest; a
// quiet minute that neither names keeps its own factor; six such minutes are filled and seven give
// no schedule; an hour that is not the week's peak hour is not checked, and says so; and with no
// minute filled each factor is the count over the mean of all 60, to the last bit.
func TestMixScheduleFillsOnlyTheMinutesThatAreOut(t *testing.T) {
	t.Parallel()
	hour := time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC)
	lines := make([]int64, 60)
	for i := range lines {
		lines[i] = 10
	}
	lines[7], lines[9], lines[20], lines[30] = 0, 4, 2, 50
	logging, entry := &fakeLogging{}, mixFixture(t, "issue-read")
	for minute, n := range lines {
		for i := range n {
			entry.Timestamp = hour.Add(time.Duration(minute)*time.Minute + time.Duration(i)*time.Second)
			logging.entries = append(logging.entries, entry)
		}
	}
	srv := httptest.NewServer(logging)
	defer srv.Close()
	tokens, err := cloudsqlTestTokens(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	capture := func(week *mixWeek, short mixShortMinutes) (mixScheduleDocument, error) {
		lr := &loggingReader{client: srv.Client(), base: srv.URL, tokens: tokens, views: []string{mixTestView}}
		return captureMixSchedule(t.Context(), lr, mixTestView, hour, week, short)
	}
	shortOf := func(out ...mixWeekMinute) mixShortMinutes {
		return func(_ context.Context, from time.Time, got []int64) ([]mixWeekMinute, error) {
			if !from.Equal(hour) || !slices.Equal(got, lines) {
				t.Errorf("the counter is compared with %v from %s, want the hour's own counts %v", got, from, lines)
			}
			return out, nil
		}
	}
	down := mixWeekMinute{Minute: 7, Why: "Dispatch had no available pod"}
	lost := mixWeekMinute{Minute: 9, Why: "the log has 4 lines and the counter 20"}

	doc, err := capture(&mixWeek{PeakHour: hour, PeakOut: []mixWeekMinute{down}},
		shortOf(mixWeekMinute{Minute: 7, Why: "the log has 0 lines and the counter 3"}, lost))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(doc.Counts, lines) || doc.Total != 616 || doc.BusiestMinute != 30 || doc.Source.Lines != 616 {
		t.Errorf("counts %v, total %d, busiest %d of %d lines; want %v, 616, 30 of 616", doc.Counts, doc.Total, doc.BusiestMinute, doc.Source.Lines, lines)
	}
	if filled := []mixScheduleFilled{{Minute: 7, Count: 0, Why: "Dispatch had no available pod; the log has 0 lines and the counter 3"},
		{Minute: 9, Count: 4, Why: lost.Why}}; !doc.MinutesChecked || !slices.Equal(doc.Filled, filled) {
		t.Errorf("checked %t, filled %+v; want %+v", doc.MinutesChecked, doc.Filled, filled)
	}
	mean, sum := 612.0/58, 0.0
	for i, f := range doc.Factors {
		want := float64(lines[i]) / mean
		if i == 7 || i == 9 {
			want = 1
		}
		if f != want {
			t.Errorf("minute %d has the factor %g, want %g", i, f, want)
		}
		sum += f
	}
	if doc.Mean != mean || math.Abs(sum-60) > 1e-9 {
		t.Errorf("the mean is %g and the factors add up to %g; want %g, the mean of the 58 other minutes, and 60", doc.Mean, sum, mean)
	}
	if _, err := readMixSchedule(writeScheduleFile(t, doc)); err != nil {
		t.Errorf("the replay refuses the schedule with filled minutes: %v", err)
	}

	doc, err = capture(&mixWeek{PeakHour: hour}, shortOf(mixWeekMinute{Minute: 30, Why: "the log has 50 lines and the counter 90"}))
	if err != nil || doc.BusiestMinute != 0 || doc.Factors[30] != 1 {
		t.Errorf("with the largest count filled: %v, busiest %d, factor %g; want minute 0, the first of the largest count left, and 1", err, doc.BusiestMinute, doc.Factors[30])
	}

	five := []mixWeekMinute{{Minute: 3, Why: "no listener answered"}, down, {Minute: 12, Why: "the counter has no value"},
		{Minute: 15, Why: "the counter has no value"}, {Minute: 41, Why: "no listener answered"}}
	doc, err = capture(&mixWeek{PeakHour: hour, PeakOut: five}, shortOf(lost))
	if err != nil || len(doc.Filled) != 6 {
		t.Fatalf("six minutes out: %v, filled %+v; want them filled", err, doc.Filled)
	}
	if _, err := readMixSchedule(writeScheduleFile(t, doc)); err != nil {
		t.Errorf("the replay refuses the schedule with six filled minutes: %v", err)
	}
	six := append(slices.Clone(five), mixWeekMinute{Minute: 52, Why: "the counter has no value"})
	if _, err := capture(&mixWeek{PeakHour: hour, PeakOut: six}, shortOf(lost)); err == nil || !strings.Contains(err.Error(), "minute 9") || !strings.Contains(err.Error(), "minute 52") {
		t.Errorf("seven minutes out: got %v, want a refusal naming each", err)
	}
	unread := errors.New("the counter did not answer")
	if _, err := capture(&mixWeek{PeakHour: hour}, func(context.Context, time.Time, []int64) ([]mixWeekMinute, error) { return nil, unread }); !errors.Is(err, unread) {
		t.Errorf("with the counter unread: got %v, want its error", err)
	}
	for name, week := range map[string]*mixWeek{"no week's file": nil, "a week whose peak is another hour": {PeakHour: hour.Add(time.Hour), PeakOut: []mixWeekMinute{down}}} {
		doc, err := capture(week, func(context.Context, time.Time, []int64) ([]mixWeekMinute, error) {
			t.Errorf("%s: the counter is read", name)
			return nil, nil
		})
		if err != nil || doc.MinutesChecked || len(doc.Filled) != 0 || !slices.Equal(doc.Counts, lines) {
			t.Errorf("%s: %v, checked %t, filled %+v, counts %v; want the counts as they are and no minute checked", name, err, doc.MinutesChecked, doc.Filled, doc.Counts)
		}
	}
	whole := scheduleFixture(t).doc
	again := whole
	again.derive()
	if again.Mean != whole.Mean || !slices.Equal(again.Factors, whole.Factors) {
		t.Errorf("with no minute filled the mean is %g and the factors %v; want the file's own, %g and %v", again.Mean, again.Factors, whole.Mean, whole.Factors)
	}
}

// TestMixScheduleRefusesAFileThatDisagrees: the reader refuses, naming the file and the field,
// each schedule whose fields disagree with each other or with the contract, and takes a zero minute.
func TestMixScheduleRefusesAFileThatDisagrees(t *testing.T) {
	t.Parallel()
	fill := func(d *mixScheduleDocument, minutes ...int) {
		out := make([]mixWeekMinute, len(minutes))
		for i, m := range minutes {
			out[i] = mixWeekMinute{Minute: m, Why: "down"}
		}
		d.fill(out)
		d.derive()
	}
	for name, tc := range map[string]struct {
		field  string
		mutate func(*mixScheduleDocument)
	}{
		"another schema": {"schema", func(d *mixScheduleDocument) { d.Schema = 2 }},
		"a part hour":    {"hour", func(d *mixScheduleDocument) { d.Hour = d.Hour.Add(time.Second) }},
		"a half-hour offset": {"hour", func(d *mixScheduleDocument) {
			d.Hour = time.Date(2026, 11, 30, 22, 0, 0, 0, time.FixedZone("x", 5*3600+1800))
		}},
		"59 counts":          {"counts", func(d *mixScheduleDocument) { d.Counts = d.Counts[:59] }},
		"61 counts":          {"counts", func(d *mixScheduleDocument) { d.Counts = append(d.Counts, 1) }},
		"59 factors":         {"factors", func(d *mixScheduleDocument) { d.Factors = d.Factors[:59] }},
		"61 factors":         {"factors", func(d *mixScheduleDocument) { d.Factors = append(d.Factors, 1) }},
		"a negative count":   {"counts[3]", func(d *mixScheduleDocument) { d.Counts[3] = -1 }},
		"a wrong total":      {"total", func(d *mixScheduleDocument) { d.Total++ }},
		"total 0":            {"total", func(d *mixScheduleDocument) { clear(d.Counts); d.Total = 0 }},
		"a wrong factor":     {"factors[46]", func(d *mixScheduleDocument) { d.Factors[46] = 1 }},
		"a negative factor":  {"factors[3]", func(d *mixScheduleDocument) { d.Factors[3] = -d.Factors[3] }},
		"a wrong busiest":    {"busiest_minute", func(d *mixScheduleDocument) { d.BusiestMinute = 34 }},
		"an incomplete read": {"source.complete", func(d *mixScheduleDocument) { d.Source.Complete = false }},
		"a filled minute and none checked": {"minutes_checked is false", func(d *mixScheduleDocument) {
			fill(d, 7)
			d.MinutesChecked = false
		}},
		"seven filled minutes":        {"names 7 minutes", func(d *mixScheduleDocument) { fill(d, 1, 2, 3, 4, 5, 6, 7) }},
		"a filled minute named twice": {"filled[1] names minute 7", func(d *mixScheduleDocument) { fill(d, 7, 7) }},
		"a filled minute 60": {"filled[0] names minute 60", func(d *mixScheduleDocument) {
			d.MinutesChecked = true
			d.Filled = []mixScheduleFilled{{Minute: 60, Why: "down"}}
		}},
		"a filled minute with no reason": {"filled[0] gives no reason", func(d *mixScheduleDocument) {
			fill(d, 7)
			d.Filled[0].Why = ""
		}},
		"a filled minute with another count": {"filled[0] gives the count 3", func(d *mixScheduleDocument) {
			fill(d, 7)
			d.Filled[0].Count = 3
		}},
		"a filled minute at its count's factor": {"factors[7]", func(d *mixScheduleDocument) {
			fill(d, 7)
			d.Factors[7] = float64(d.Counts[7]) / d.Mean
		}},
		"factors of the mean of all 60 minutes": {"factors[0]", func(d *mixScheduleDocument) {
			all := d.Factors
			fill(d, 7)
			d.Factors = all
			d.Factors[7] = 1
		}},
		"a filled minute as the busiest": {"busiest_minute", func(d *mixScheduleDocument) {
			fill(d, 46)
			d.BusiestMinute = 46
		}},
		"requests in a filled minute alone": {"total is 3", func(d *mixScheduleDocument) {
			clear(d.Counts)
			d.Counts[7] = 3
			fill(d, 7)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := scheduleFixture(t).doc
			d.Counts, d.Factors = slices.Clone(d.Counts), slices.Clone(d.Factors)
			tc.mutate(&d)
			path := writeScheduleFile(t, d)
			if _, err := readMixSchedule(path); err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("got %v, want a refusal naming %s and %s", err, path, tc.field)
			}
		})
	}
	b, err := os.ReadFile(mixScheduleFixture)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"1e400", "NaN"} {
		path := filepath.Join(t.TempDir(), "schedule.json")
		if err := os.WriteFile(path, []byte(strings.Replace(string(b), "0.9871195804341094", value, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readMixSchedule(path); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("factor %s: got %v, want a refusal naming %s", value, err, path)
		}
	}
	d := scheduleFixture(t).doc
	d.Counts = slices.Clone(d.Counts)
	d.Counts[0], d.Counts[51] = 0, d.Counts[46]
	d.derive()
	if d.BusiestMinute != 46 {
		t.Fatalf("a tie's busiest minute is %d, want the first, 46", d.BusiestMinute)
	}
	if s, err := readMixSchedule(writeScheduleFile(t, d)); err != nil || s.doc.Factors[0] != 0 {
		t.Fatalf("a zero minute: %v, factor %v", err, s)
	}
	d.BusiestMinute = 51
	if _, err := readMixSchedule(writeScheduleFile(t, d)); err == nil || !strings.Contains(err.Error(), "busiest_minute") {
		t.Errorf("a tie named at its second minute: got %v, want a refusal of busiest_minute", err)
	}
}

// TestMixScheduleRefusesAWindowItCannotShape: each refusal of -schedule and
// -schedule-start-minute, by its message; a window that ends at the hour's end is taken.
func TestMixScheduleRefusesAWindowItCannotShape(t *testing.T) {
	t.Parallel()
	plan := func(args ...string) (mixPlanCounts, error) {
		return mixReplayPlanOf(append([]string{"-source", "mix", "-mix", mixFixtureFile, "-copy", copyFixtureFile, "-rate-multiple", "0.01", "-session-multiple", "0.01"}, args...))
	}
	later := scheduleFixture(t).doc
	later.Hour = later.Hour.Add(24 * time.Hour)
	outside := writeScheduleFile(t, later)
	for name, tc := range map[string]struct {
		args []string
		want []string
	}{
		"a start without a schedule": {[]string{"-schedule-start-minute", "0"}, []string{"-schedule-start-minute requires -schedule"}},
		"start 60":                   {[]string{"-schedule", mixScheduleFixture, "-schedule-start-minute", "60"}, []string{"-schedule-start-minute must be 0 to 59, not 60"}},
		"a window past the hour":     {[]string{"-schedule", mixScheduleFixture, "-schedule-start-minute", "50", "-duration", "11m"}, []string{"would cross the end of source minute 59", "2026-11-30T22:00:00Z"}},
		"-mix-hour day":              {[]string{"-schedule", mixScheduleFixture, "-mix-hour", "day"}, []string{"-mix-hour day cannot be used with -schedule"}},
		"another hour":               {[]string{"-schedule", mixScheduleFixture, "-mix-hour", "14"}, []string{"-mix-hour 14 resolves to hour 14", "2026-11-30T22:00:00Z"}},
		"a peak of another hour":     {[]string{"-schedule", mixScheduleFixture, "-mix-hour", "peak"}, []string{"-mix-hour peak resolves to hour 14", "2026-11-30T22:00:00Z"}},
		"an hour outside the day":    {[]string{"-schedule", outside}, []string{"outside the mix's day", "2026-12-01T22:00:00Z"}},
		"phase copies":               {[]string{"-schedule", mixScheduleFixture, "-phase-copies", "1"}, []string{"-schedule cannot be used with -phase-copies"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := plan(tc.args...)
			for _, want := range tc.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("got %v, want a refusal holding %q", err, want)
				}
			}
		})
	}
	for _, source := range []string{sourceRequests, sourceReplay} {
		if err := runLoad([]string{"-source", source, "-schedule-start-minute", "0"}); err == nil || !strings.Contains(err.Error(), "-schedule-start-minute applies only to -source mix") {
			t.Errorf("-source %s: got %v, want -schedule-start-minute refused", source, err)
		}
	}
	if err := runLoad([]string{"-source", sourceReplay, "-schedule", "1x:60s"}); err == nil || !strings.Contains(err.Error(), "-schedule cannot be used with -source replay") {
		t.Errorf("bundle replay with -schedule: got %v", err)
	}
	for _, tc := range []struct {
		args          []string
		start, minute int
		rows          int
	}{
		{[]string{"-schedule", mixScheduleFixture, "-schedule-start-minute", "59", "-duration", "1m"}, 59, 59, 1},
		{[]string{"-schedule", mixScheduleFixture, "-mix-hour", "22", "-schedule-start-minute", "39", "-duration", "15m"}, 39, 53, 15},
		{[]string{"-schedule", mixScheduleFixture, "-duration", "90s"}, 0, 1, 2},
	} {
		p, err := plan(tc.args...)
		if err != nil {
			t.Errorf("%v: %v", tc.args, err)
			continue
		}
		if s := p.Schedule; p.MixHour != "22" || s == nil || s.StartMinute != tc.start || len(s.Minutes) != tc.rows || s.Minutes[tc.rows-1].Minute != tc.minute {
			t.Errorf("%v: mix hour %s, schedule %+v; want hour 22, %d rows from minute %d to %d", tc.args, p.MixHour, p.Schedule, tc.rows, tc.start, tc.minute)
		} else if last := s.Minutes[tc.rows-1].Seconds; (tc.rows == 2) != (last == 30) {
			t.Errorf("%v: the last row covers %g s", tc.args, last)
		}
	}
}

// TestMixScheduleCheckNeedsNoCopy: loadgen schedule-check refuses, with no copy record, a
// schedule file whose fields disagree, a window past the hour's end, an hour outside the mix's
// day, and -mix-hour day or another hour, by the messages replay-plan -source mix gives; it takes
// the fixture, and -mix-hour peak, whose busiest hour needs the copy.
func TestMixScheduleCheckNeedsNoCopy(t *testing.T) {
	t.Parallel()
	check := func(args ...string) (string, error) {
		var out strings.Builder
		err := runScheduleCheck(append([]string{"-mix", mixFixtureFile}, args...), &out)
		return out.String(), err
	}
	incomplete := scheduleFixture(t).doc
	incomplete.Source.Complete = false
	unread := writeScheduleFile(t, incomplete)
	later := scheduleFixture(t).doc
	later.Hour = later.Hour.Add(24 * time.Hour)
	outside := writeScheduleFile(t, later)
	for name, tc := range map[string]struct {
		args []string
		want []string
	}{
		"an incomplete read":      {[]string{"-schedule", unread}, []string{unread, "source.complete"}},
		"a window past the hour":  {[]string{"-schedule", mixScheduleFixture, "-schedule-start-minute", "50", "-duration", "11m"}, []string{"would cross the end of source minute 59", "2026-11-30T22:00:00Z"}},
		"an hour outside the day": {[]string{"-schedule", outside}, []string{"outside the mix's day", "2026-12-01T22:00:00Z"}},
		"-mix-hour day":           {[]string{"-schedule", mixScheduleFixture, "-mix-hour", "day"}, []string{"-mix-hour day cannot be used with -schedule"}},
		"another hour":            {[]string{"-schedule", mixScheduleFixture, "-mix-hour", "14"}, []string{"-mix-hour 14 resolves to hour 14", "2026-11-30T22:00:00Z"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := check(tc.args...)
			for _, want := range tc.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("got %v, want a refusal holding %q", err, want)
				}
			}
		})
	}
	for _, args := range [][]string{
		{"-schedule", mixScheduleFixture},
		{"-schedule", mixScheduleFixture, "-mix-hour", "22", "-schedule-start-minute", "39", "-duration", "15m"},
		{"-schedule", mixScheduleFixture, "-mix-hour", "peak"},
	} {
		if out, err := check(args...); err != nil || !strings.Contains(out, filepath.Base(mixScheduleFixture)) {
			t.Errorf("%v: %v, printed %q; want the fixture taken", args, err, out)
		}
	}
}

// TestMixScheduleIsTheOneThatALoadByAgentsNames: schedule-check takes a load by agents (schema 2),
// whose requests are weighted, with the schedule of production's raw counts that shapes it, for the
// whole hour; it refuses the same counts in another file, a schedule of another hour and one of
// another day, and a load that names no schedule; a capture (schema 1) takes any file of its day.
//
//nolint:paralleltest // it runs mix-fetch, whose client sends on http.DefaultTransport.
func TestMixScheduleIsTheOneThatALoadByAgentsNames(t *testing.T) {
	derived := agentsMixFile(t)
	check := func(mix string, args ...string) error {
		return runScheduleCheck(append([]string{"-mix", mix, "-duration", "1h"}, args...), io.Discard)
	}
	for _, args := range [][]string{
		{"-schedule", mixScheduleFixture},
		{"-schedule", mixScheduleFixture, "-mix-hour", "22"},
		{"-schedule", mixScheduleFixture, "-mix-hour", "peak"},
	} {
		if err := check(derived, args...); err != nil {
			t.Errorf("%v: %v; want the schedule that the load names taken", args, err)
		}
	}
	in := scheduleFixture(t)
	recounted, earlier, later := in.doc, in.doc, in.doc
	recounted.Source.PagesRead++
	earlier.Hour = earlier.Hour.Add(-time.Hour)
	later.Hour = later.Hour.Add(24 * time.Hour)
	again := writeScheduleFile(t, recounted)
	for name, tc := range map[string]struct {
		path string
		want []string
	}{
		"another file of the hour": {again, []string{filepath.Base(again), in.sha256}},
		"another hour":             {writeScheduleFile(t, earlier), []string{"2026-11-30T21:00:00Z", "2026-11-30T22:00:00Z"}},
		"another day":              {writeScheduleFile(t, later), []string{"outside the mix's day", "2026-12-01T22:00:00Z"}},
	} {
		err := check(derived, "-schedule", tc.path)
		for _, want := range tc.want {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: got %v, want a refusal holding %q", name, err, want)
			}
		}
	}
	if err := check(mixFixtureFile, "-schedule", again); err != nil {
		t.Errorf("a capture with another file of its hour: %v; want it taken", err)
	}
	doc, _, err := readMixFile(derived)
	if err != nil {
		t.Fatal(err)
	}
	doc.Agents.ScheduleSHA256 = ""
	if err := in.checkDay(doc); err == nil || !strings.Contains(err.Error(), "names no schedule") {
		t.Errorf("a load by agents that names no schedule: got %v, want a refusal", err)
	}
}

// TestMixScheduleShapesEachSourceMinute walks, with no sleep, the rate plan runMix,
// startLiveOpens and planMix all build: over the whole hour and from minute 39 for 15 minutes,
// each minute offers within 5% of its factor times the mean minute at the run's multiple. The
// same walk with the schedule dropped, or with the start minute ignored, misses that bound.
func TestMixScheduleShapesEachSourceMinute(t *testing.T) {
	t.Parallel()
	in := scheduleFixture(t)
	if in.doc.Total != 1010759 || in.doc.BusiestMinute != 46 || in.doc.Counts[46] != 20333 || in.doc.Counts[34] != 12684 {
		t.Fatalf("the fixture is not the 2026-11-30 22:00Z count: %+v", in.doc)
	}
	const perSecond, multiple = 100.0, 10.0
	const meanMinute = perSecond * multiple * 60
	start := time.Unix(0, 0).UTC()
	walk := func(o mixReplayOptions, duration time.Duration) []int64 {
		counts := make([]int64, duration/time.Minute)
		s := &mixSetup{opt: o}
		openLoopPlan(1, requestStream, s.mixRatePlan(perSecond*multiple, start, start), start, start.Add(duration), func(_ *rand.Rand, at time.Time, _ bool) bool {
			counts[at.Sub(start)/time.Minute]++
			return true
		})
		return counts
	}
	near5 := func(got int64, want float64) bool { return math.Abs(float64(got)-want) <= 0.05*want }
	for _, tc := range []struct {
		start    int
		duration time.Duration
	}{{0, time.Hour}, {39, 15 * time.Minute}} {
		t.Run(fmt.Sprint(tc.start), func(t *testing.T) {
			t.Parallel()
			shaped := walk(mixReplayOptions{schedule: in, scheduleStart: tc.start}, tc.duration)
			for i, n := range shaped {
				if want := in.doc.Factors[tc.start+i] * meanMinute; !near5(n, want) {
					t.Errorf("source minute %d offered %d, want %.0f within 5%%", tc.start+i, n, want)
				}
			}
			flat := walk(mixReplayOptions{}, tc.duration)
			for i, n := range flat {
				if !near5(n, meanMinute) {
					t.Errorf("without the schedule minute %d offered %d, want the mean %.0f within 5%%", i, n, meanMinute)
				}
			}
			if busiest := in.doc.Factors[46] * meanMinute; near5(flat[46-tc.start], busiest) {
				t.Errorf("without the schedule minute 46 offered %d, within 5%% of its scheduled %.0f", flat[46-tc.start], busiest)
			}
			if tc.start != 0 {
				unshifted := walk(mixReplayOptions{schedule: in}, tc.duration)
				if want := in.doc.Factors[43] * meanMinute; near5(unshifted[43-tc.start], want) {
					t.Errorf("with the start minute ignored source minute 43 offered %d, within 5%% of its %.0f", unshifted[43-tc.start], want)
				}
			}
		})
	}

	s := mixTestSetup(t, mixReplayOptions{hour: "22", schedule: in, scheduleStart: 39, rate: 10, sessions: 10})
	p := planMix(s, 15*time.Minute, requestStream)
	if p.Schedule == nil || p.Schedule.Name != "schedule-2026-11-30T22.json" || p.Schedule.SHA256 != in.sha256 || !p.Schedule.Hour.Equal(in.doc.Hour) ||
		p.Schedule.StartMinute != 39 || p.Schedule.BusiestMinute != 46 || len(p.Schedule.Minutes) != 15 {
		t.Fatalf("replay-plan's schedule %+v", p.Schedule)
	}
	var planned int64
	for i, m := range p.Schedule.Minutes {
		planned += m.Offered
		want := in.doc.Factors[39+i] * (s.drawnPerSecond() + s.liveOpens.total) * 60
		if m.Minute != 39+i || !m.At.Equal(in.doc.Hour.Add(time.Duration(39+i)*time.Minute)) || m.Seconds != 60 || !near5(m.Offered, want) {
			t.Errorf("replay-plan's minute %+v, want minute %d offering %.0f within 5%%", m, 39+i, want)
		}
	}
	if planned != int64(p.Offered+p.Polls) {
		t.Errorf("replay-plan's minutes offer %d, its totals %d requests and %d polls", planned, p.Offered, p.Polls)
	}
	s.opt.schedule = nil
	if planMix(s, time.Minute, requestStream).Schedule != nil {
		t.Error("a plan without -schedule names a schedule")
	}
}

// TestMixScheduleKeepsEachRoutesPlannedCount: over the whole hour, at a steady rate, with
// production's factors and with factors that hold filled minutes, each route's own rate plan
// spends exactly its rate a second times 3,600 as the hour ends, and the plan's drawn requests
// are that many to within their chance; a route of 10 requests an hour is held to it as one of
// 5,000 is.
func TestMixScheduleKeepsEachRoutesPlannedCount(t *testing.T) {
	t.Parallel()
	inHour := map[string]float64{
		"GET /api/v1/issues/{key}/events":    5000,
		"GET /api/v1/search":                 500,
		"POST /api/v1/issues/{key}/comments": 100,
		"GET /ws/live":                       100,
		"POST /api/v1/issues":                10,
	}
	d := scheduleFixture(t).doc
	d.Counts = slices.Clone(d.Counts)
	d.Counts[7], d.Counts[34] = 0, 3
	d.fill([]mixWeekMinute{{Minute: 7, Why: "Dispatch had no available pod"}, {Minute: 34, Why: "the counter has no value"}})
	d.derive()
	filled, err := readMixSchedule(writeScheduleFile(t, d))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Unix(0, 0).UTC()
	for name, in := range map[string]*mixScheduleInput{"a steady rate": nil, "production's minutes": scheduleFixture(t), "two filled minutes": filled} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := mixTestSetup(t, mixReplayOptions{hour: "22", schedule: in})
			p := planMix(s, time.Hour, requestStream)
			for route, want := range inHour {
				if e := planEntry(t, p, route); !within(e.PerSecond*3600, want, 1e-9*want) {
					t.Errorf("%s is planned at %g a second, want %g in the hour", route, e.PerSecond, want)
				}
			}
			for _, e := range p.Entries {
				count := e.PerSecond * 3600
				if count == 0 {
					continue
				}
				spent, ok := nextArrival(s.mixRatePlan(e.PerSecond, start, start), start, count)
				if off := spent.Sub(start) - time.Hour; !ok || off.Abs() > time.Millisecond {
					t.Errorf("%s has planned its %g requests %s from the hour's end, want at it", e.Name, count, off)
				}
				if off := math.Abs(float64(e.Offered) - count); off > 4*math.Sqrt(count)+4 {
					t.Errorf("%s draws %d requests of a planned %g, over 4 standard deviations off", e.Name, e.Offered, count)
				}
			}
		})
	}
}

// TestMixScheduleCountsTheRunsMinutes: a real runMix with a schedule from source minute 59 counts
// each offered arrival in the row of its scheduled minute, the cap's refusals as dropped, and as
// sent only the requests the transport wrote.
func TestMixScheduleCountsTheRunsMinutes(t *testing.T) {
	t.Parallel()
	var served atomic.Int64
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.Add(1)
		select {
		case <-held:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()
	defer release()
	s := mixTestSetup(t, mixReplayOptions{hour: "22", only: "GET /api/v1/issues/{key}/events", schedule: scheduleFixture(t), scheduleStart: 59, rate: 100})
	st := &step{cfg: runConfig{rngSeed: 1, warmup: 100 * time.Millisecond, duration: 1500 * time.Millisecond}, lg: newLogger("test", io.Discard), ids: s.sessionIDs()}
	st.mix = newMixRun(s, st.lg)
	st.mix.ids = st.ids
	st.mix.inflightCap = 2
	st.openWindow(time.Now())
	load, done := st.runMix(context.Background(), newAPI(srv.URL, "", 8), &population{requestStream: requestStream})
	counts := st.mix.counts[s.entries[0].Name]
	testwait.Until(t, "the in-flight cap to drop an arrival of the window", func() (int64, bool) {
		dropped := counts.dropped.Load()
		return dropped, dropped > 0
	})
	release()
	testwait.Receive(t, "the run's window to end", done)
	recs := load.recs.snapshot()
	rec := st.mix.record(recs, nil, nil, mixSocketCounts{})
	if rec.Schedule == nil || len(rec.Schedule.Minutes) != 1 {
		t.Fatalf("the record's schedule %+v, want one row", rec.Schedule)
	}
	row, e := rec.Schedule.Minutes[0], rec.Entries[0]
	if row.Minute != 59 || !row.At.Equal(time.Date(2026, 11, 30, 22, 59, 0, 0, time.UTC)) || row.Seconds != 1.5 || row.Factor != scheduleFixture(t).doc.Factors[59] {
		t.Errorf("row %+v, want source minute 59 at 22:59Z for 1.5 s", row)
	}
	if row.Offered == 0 || row.Offered != e.Offered || row.Dropped != e.Dropped || row.Dropped == 0 {
		t.Errorf("row offered %d dropped %d; the entry offered %d dropped %d; want equal and some dropped", row.Offered, row.Dropped, e.Offered, e.Dropped)
	}
	if row.Sent != int64(len(recs)) || row.Sent > row.Offered-row.Dropped || row.Sent > served.Load() {
		t.Errorf("row sent %d; %d requests recorded, %d served, %d offered less dropped", row.Sent, len(recs), served.Load(), row.Offered-row.Dropped)
	}
	minute := st.mix.scheduleLedger.minute(st.winStart)
	before := minute.sent.Load()
	st.mix.send(context.Background(), refusedTestDial(), mixRequest{entry: s.entries[0], method: http.MethodGet, path: "/api/v1/issues/FIXT-1/events", scheduleMinute: minute}, true, &requestLoad{recs: newCollector[reqRec](1)})
	if minute.sent.Load() != before {
		t.Error("a request whose dial was refused counts as sent")
	}
}

func TestMixEntryAndGateCountOnlyTransportWrites(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	for _, measuredEdit := range []bool{false, true} {
		t.Run(fmt.Sprintf("edit=%t", measuredEdit), func(t *testing.T) {
			s := mixTestSetup(t, mixReplayOptions{only: "GET /api/v1/issues/{key}/events", hour: "22", schedule: scheduleFixture(t)})
			mr := newMixRun(s, newLogger("test", io.Discard))
			from := time.Now()
			mr.scheduleWindow(from, from.Add(time.Minute))
			entry := s.entries[0]
			minute := mr.scheduleLedger.minute(from)
			recs := newCollector[reqRec](100)
			load := &requestLoad{recs: recs}
			good := newAPI(srv.URL, "", 1)
			defer good.client.CloseIdleConnections()
			for i := range 100 {
				mr.counts[entry.Name].offered.Add(1)
				minute.offered.Add(1)
				req := mixRequest{entry: entry, method: http.MethodGet, path: "/api/v1/issues/FIXT-1/events", scheduleMinute: minute}
				if measuredEdit {
					walks := newMixEditWalks("")
					walks.slots = map[string]*mixEditSlot{"doc": {read: true}}
					req.body = &mixEdit{walks: walks, id: "doc", refused: true}
				}
				a := good
				if i >= 94 {
					a = refusedTestDial()
				}
				mr.send(t.Context(), a, req, true, load)
			}
			rec := mr.record(recs.snapshot(), nil, nil, mixSocketCounts{})
			e := rec.Entries[0]
			if e.Offered != 100 || e.Sent != 94 || e.Unsent != 6 || e.Answered != 94 || !e.Unmeasured ||
				rec.Schedule.Minutes[0].Sent != 94 {
				t.Fatalf("entry %+v, minute %+v; want 100 offered, 94 written/answered, six unsent and unmeasured", e, rec.Schedule.Minutes[0])
			}
			sum := summarizeRequests(recs.snapshot(), load.sends.snapshot(), 0, nil, 100.0/60, 60)
			if rs := sum.Routes[entry.Name]; sum.Sent != 94 || sum.Answered != 94 || sum.LatencyMs.N != 100 || rs.Count != 100 || rs.Status["503"] != 94 ||
				sum.Refusals.RefusalMs.N != 94 || sum.Refusals.ConnectionFailures[connectRefused] != 6 {
				t.Errorf("requests.sent %d, answered %d, %d latencies, refusals %+v, route %+v; want the entry's and minute's 94 sends and answers, with all 100 outcomes kept, 94 of them 503 and six refused dials",
					sum.Sent, sum.Answered, sum.LatencyMs.N, sum.Refusals, rs)
			}
			if sum.SentPerS != 94.0/60 || !sum.BelowTarget {
				t.Errorf("request rate %g, below target %t; want 94/60 and below the 100/60 target", sum.SentPerS, sum.BelowTarget)
			}
			short, err := shortEntriesOf(rec)
			if err != nil || len(short) != 1 || short[0].Sent != 94 {
				t.Fatalf("short entries %+v (%v), want the same 94 writes", short, err)
			}
			facts := loadFactsOf(metaFile{}, summary{Mix: rec}, from, from.Add(time.Minute))
			var gate *measure
			for _, m := range loadMeasures(judgeInput{Load: facts, Floors: floorsTenfold}) {
				if m.ID == measureLoadSentOverOffered {
					gate = &m
				}
			}
			if gate == nil || gate.State != measureFail || gate.Value == nil || *gate.Value != 0.94 {
				t.Fatalf("sent-rate gate %+v, want a gated failure at 0.94", gate)
			}
		})
	}
}

// TestMixScheduleCountsLiveOpensInTheirMinute: the live opens a schedule shapes land in the row
// of their scheduled source minute, each sent once its upgrade request was written, whether the
// server answers it or closes without an answer; an open whose connection is refused is offered
// and not sent.
//
//nolint:paralleltest // its sockets must each start before the one that replaces it, which the load of tests running beside it could delay.
func TestMixScheduleCountsLiveOpensInTheirMinute(t *testing.T) {
	answering := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"events_start","sub":"events","since":"","replay_complete":true}`)); err != nil {
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer answering.Close()
	unanswering, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unanswering.Close() }()
	go func() {
		for {
			conn, err := unanswering.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_, _ = http.ReadRequest(bufio.NewReader(conn))
			}()
		}
	}()
	refusing, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := "http://" + refusing.Addr().String()
	if err := refusing.Close(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, dispatch string
		sent, answered bool
	}{
		{"opens the server answers", answering.URL, true, true},
		{"opens whose upgrade the server reads and closes unanswered", "http://" + unanswering.Addr().String(), true, false},
		{"opens whose connection is refused", refused, false, false},
	} {
		row, entry, requests, scheduled := scheduledLiveOpens(t, c.dispatch)
		var sent int64
		if c.sent {
			sent = int64(scheduled)
		}
		if row.Minute != 59 || row.Offered != int64(scheduled) || row.Sent != sent || row.Dropped != 0 {
			t.Errorf("%s: row %+v, want the %d scheduled opens offered and %d sent in source minute 59", c.name, row, scheduled, sent)
		}
		if entry.Offered != row.Offered || entry.Sent != row.Sent || entry.Unsent != row.Offered-row.Sent ||
			entry.Unmeasured != !c.sent {
			t.Errorf("%s: entry %+v disagrees with minute %+v", c.name, entry, row)
		}
		var answered int
		if c.answered {
			answered = scheduled
		}
		if rs := requests.Routes[entry.Name]; int64(requests.Sent) != sent || requests.Answered != answered || rs.Tolerated != answered || rs.Count != scheduled {
			t.Errorf("%s: requests.sent %d, answered %d, route %+v; want the minute's and entry's %d sends, %d answered 101 and all %d opens kept",
				c.name, requests.Sent, requests.Answered, rs, sent, answered, scheduled)
		}
	}
}

func scheduledLiveOpens(t *testing.T, dispatch string) (mixScheduleMinute, mixEntryRecord, requestsSummary, int) {
	t.Helper()
	url, err := liveSocketURL(dispatch, liveSocketDevBuild)
	if err != nil {
		t.Fatal(err)
	}
	s := mixTestSetup(t, mixReplayOptions{hour: "22", schedule: scheduleFixture(t), scheduleStart: 59, rate: 360, sessions: 0.1})
	st := &step{cfg: runConfig{rngSeed: 1, live: s.liveSockets, warmup: 300 * time.Millisecond, duration: time.Second},
		lg: newLogger("test", io.Discard), ids: s.sessionIDs()}
	st.mix = newMixRun(s, st.lg)
	st.openWindow(time.Now())
	scheduled := 0
	openLoopPlan(st.cfg.rngSeed, mixLiveOpenStream, s.mixRatePlan(s.liveOpens.total, st.start, st.winStart), st.winStart, st.winEnd, func(_ *rand.Rand, _ time.Time, in bool) bool {
		if in {
			scheduled++
		}
		return true
	})
	if scheduled < 5 {
		t.Fatalf("the window schedules %d opens; the test needs some", scheduled)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := st.startDashboard(ctx, url, nil)
	join := sync.OnceFunc(func() {
		cancel()
		d.wait()
	})
	defer join()
	recs := newCollector[reqRec](64)
	load := &requestLoad{recs: recs}
	testwait.Receive(t, "the opens' schedule to end with the window", st.startLiveOpens(ctx, d, load))
	testwait.Until(t, "every scheduled open dialed", func() (string, bool) {
		n := len(recs.snapshot())
		return fmt.Sprintf("%d of %d dialed", n, scheduled), n == scheduled
	})
	join()
	snap := recs.snapshot()
	rec := st.mix.record(snap, nil, nil, mixSocketCounts{})
	if rec.Schedule == nil || len(rec.Schedule.Minutes) != 1 {
		t.Fatalf("the record's schedule %+v, want one row", rec.Schedule)
	}
	for _, entry := range rec.Entries {
		if entry.Route == accesslog.LiveSocketRoute {
			return rec.Schedule.Minutes[0], entry, summarizeRequests(snap, load.sends.snapshot(), 0, nil, 0, st.cfg.duration.Seconds()), scheduled
		}
	}
	t.Fatal("the plan holds no live-open entry")
	return mixScheduleMinute{}, mixEntryRecord{}, requestsSummary{}, 0
}

// TestMixScheduleLedgerCountsByScheduledTime: an arrival counts in the source minute of its
// scheduled time, the window's edges are exact, and a partial last minute keeps its seconds.
func TestMixScheduleLedgerCountsByScheduledTime(t *testing.T) {
	t.Parallel()
	s := mixTestSetup(t, mixReplayOptions{hour: "22", schedule: scheduleFixture(t), scheduleStart: 39})
	mr := newMixRun(s, newLogger("test", io.Discard))
	start := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	mr.scheduleWindow(start, start.Add(61*time.Second))
	for _, at := range []time.Time{start, start.Add(time.Minute - 1), start.Add(time.Minute)} {
		mr.scheduleLedger.minute(at).offered.Add(1)
	}
	for _, at := range []time.Time{start.Add(-1), start.Add(61 * time.Second)} {
		if mr.scheduleLedger.minute(at) != nil {
			t.Errorf("%s, outside the window, has a row", at)
		}
	}
	r := mr.recordedSchedule()
	if len(r.Minutes) != 2 || r.Minutes[0].Minute != 39 || r.Minutes[0].Offered != 2 || r.Minutes[0].Seconds != 60 ||
		r.Minutes[1].Minute != 40 || r.Minutes[1].Offered != 1 || r.Minutes[1].Seconds != 1 {
		t.Errorf("rows %+v, want minute 39 with 2 over 60 s and minute 40 with 1 over 1 s", r.Minutes)
	}
	if newMixRun(mixTestSetup(t, mixReplayOptions{}), newLogger("test", io.Discard)).recordedSchedule() != nil {
		t.Error("a run without a schedule records one")
	}
}

// TestMixScheduleReachesTheReport: summary.json's schedule goes through judge-input into
// report.json's run and REPORT.md's Schedule section, with the busiest minute's time and factor
// and each filled minute's reason and old count; a record from before minutes were checked says
// that none was; an input without a schedule renders no section.
func TestMixScheduleReachesTheReport(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	shape := scheduleFixture(t)
	shape.doc.MinutesChecked = true
	shape.doc.Filled = []mixScheduleFilled{{Minute: 12, Count: 3, Why: "Dispatch had no available pod"}}
	s := mixTestSetup(t, mixReplayOptions{hour: "22", schedule: shape, scheduleStart: 39})
	evidence := s.scheduleRecord(61 * time.Second)
	evidence.Minutes[0].Offered, evidence.Minutes[0].Dropped, evidence.Minutes[0].Sent = 401, 7, 390
	evidence.Minutes[1].Offered, evidence.Minutes[1].Sent = 6, 6
	b, err := json.Marshal(summary{Mix: &mixRecord{MixSHA256: "mixsha", CopySHA256: "copysha", CorpusMultiple: 10, RateMultiple: 1, SessionMultiple: 1,
		Entries: []mixEntryRecord{issueReadPlanned}, Schedule: evidence}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(readAssembledInput(t, dir).Run.Schedule); string(got) != string(want) {
		t.Fatalf("judge-input's schedule %s, want %s", got, want)
	}
	in, run, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	r := judgeReport(in, run, runJudgeMeasures(in))
	b, err = json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var read struct {
		Run struct {
			Schedule json.RawMessage `json:"schedule"`
		} `json:"run"`
	}
	if err := json.Unmarshal(b, &read); err != nil {
		t.Fatal(err)
	}
	if string(read.Run.Schedule) != string(want) {
		t.Fatalf("report.json's run schedule %s, want %s", read.Run.Schedule, want)
	}
	md := renderReportMarkdown(r)
	for _, row := range []string{"## Schedule\n", "File `schedule-2026-11-30T22.json`, SHA-256 `" + evidence.SHA256 + "`.",
		"Source hour 2026-11-30T22:00:00Z; start minute 39. Busiest minute 46, 2026-11-30T22:46:00Z: 20333 requests, factor 1.20699395.",
		"| 12 | 2026-11-30T22:12:00Z | 3 | Dispatch had no available pod |",
		"| 39 | 2026-11-30T22:39:00Z | 1.00219736 | 60 | 401 | 7 | 390 |", "| 40 | 2026-11-30T22:40:00Z | 1.07746753 | 1 | 6 | 0 | 6 |"} {
		if !strings.Contains(md, row) {
			t.Errorf("REPORT.md lacks %q", row)
		}
	}
	var unchecked mixScheduleRecord
	if err := json.Unmarshal([]byte(`{"name":"schedule-2026-11-30T22.json","hour":"2026-11-30T22:00:00Z","busiest_minute":46,"busiest_count":20333,"busiest_factor":1.20699395}`), &unchecked); err != nil {
		t.Fatal(err)
	}
	var section strings.Builder
	renderScheduleMarkdown(&section, &unchecked)
	if !strings.Contains(section.String(), "No minute was checked") {
		t.Errorf("a record with no word on its minutes reads as if they were checked:\n%s", section.String())
	}

	old := judgeInputFixture(t)
	readAssembledInput(t, old)
	in, run, err = readJudgeInput(old)
	if err != nil {
		t.Fatal(err)
	}
	if r := judgeReport(in, run, runJudgeMeasures(in)); r.Run.Schedule != nil || strings.Contains(renderReportMarkdown(r), "## Schedule") {
		t.Error("a run without a schedule has a Schedule section")
	}
}
