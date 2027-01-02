package main

import (
	"context"
	"errors"
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type walFsyncAnswer struct {
	c   walFsyncCounters
	err error
}

type walFsyncSequence struct {
	pgStatsDB
	answers []walFsyncAnswer
}

func (s *walFsyncSequence) walFsyncs(context.Context) (walFsyncCounters, error) {
	a := s.answers[0]
	s.answers = s.answers[1:]
	return a.c, a.err
}

func walCounters(fsyncs int64, ms float64) walFsyncAnswer {
	return walFsyncAnswer{c: walFsyncCounters{timing: true, rows: 28, fsyncs: fsyncs, fsyncTimeMs: ms}}
}

// TestWALFsyncSamplerKeepsEachWholeMinute: each minute holds the fsyncs and fsync time between one
// read of pg_stat_io and the next, and their mean; a minute of no fsync has no mean. A failed read
// loses the minutes on both sides of it, and a span over a minute and a half is no minute, so no
// entry stands for more than the minute it names.
func TestWALFsyncSamplerKeepsEachWholeMinute(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	db := &walFsyncSequence{answers: []walFsyncAnswer{
		walCounters(0, 0), walCounters(100, 1000), {err: errors.New("canceling statement due to statement timeout")},
		walCounters(300, 5000), walCounters(400, 13000), walCounters(500, 14000), walCounters(500, 14000),
	}}
	w := newWALFsyncSampler(time.Minute, log.New(io.Discard, "", 0))
	w.read(db, at(0))
	if w.due(at(59)) || !w.due(at(60)) {
		t.Errorf("after a read at %s the next is due at 59 s: %t, at 60 s: %t; want only at 60 s", at(0), w.due(at(59)), w.due(at(60)))
	}
	for _, s := range []int{60, 120, 180, 240, 340, 400} {
		w.read(db, at(s))
	}
	got := w.reading()
	want := []struct {
		from, to int
		fsyncs   int64
		ms       float64
		mean     *float64
	}{{0, 60, 100, 1000, new(10.0)}, {180, 240, 100, 8000, new(80.0)}, {340, 400, 0, 0, nil}}
	if len(got.Minutes) != len(want) {
		t.Fatalf("the reading holds %d minutes, want %d: %+v", len(got.Minutes), len(want), got.Minutes)
	}
	for i, w := range want {
		m := got.Minutes[i]
		meanOK := (m.MeanMs == nil) == (w.mean == nil) && (w.mean == nil || *m.MeanMs == *w.mean)
		if !m.From.Equal(at(w.from)) || !m.To.Equal(at(w.to)) || m.Fsyncs != w.fsyncs || m.FsyncTimeMs != w.ms || !meanOK {
			t.Errorf("minute %d is %+v (mean %v), want %s to %s with %d fsyncs of %g ms, mean %v", i, m, m.MeanMs, at(w.from), at(w.to), w.fsyncs, w.ms, w.mean)
		}
	}
	if got.Failures != 1 || got.Reason != "" {
		t.Errorf("the reading has %d failures and the reason %q, want 1 and none", got.Failures, got.Reason)
	}
}

// TestWALFsyncSamplerNamesWhyItReadsNoMinute: a server whose pg_stat_io has no wal row (before
// PostgreSQL 18), or whose WAL fsyncs are untimed (track_wal_io_timing off), would give fsyncs of no
// time, so the reading holds a reason and no minute, and reads no more.
func TestWALFsyncSamplerNamesWhyItReadsNoMinute(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name   string
		answer walFsyncCounters
		reason string
	}{
		{"no wal row", walFsyncCounters{timing: true}, "no row of object wal"},
		{"untimed", walFsyncCounters{rows: 28, fsyncs: 5}, "track_wal_io_timing is off"},
	} {
		db := &walFsyncSequence{answers: []walFsyncAnswer{{c: c.answer}}}
		w := newWALFsyncSampler(time.Minute, log.New(io.Discard, "", 0))
		w.read(db, t0)
		got := w.reading()
		if !strings.Contains(got.Reason, c.reason) || len(got.Minutes) != 0 || w.due(t0.Add(time.Hour)) {
			t.Errorf("%s: the reading is %+v and a read is due an hour on: %t; want the reason %q, no minute and no read", c.name, got, w.due(t0.Add(time.Hour)), c.reason)
		}
	}
}

// TestPGStatementsKeepsTheFunctionsCallsOfEachEdge: pg-statements keeps what pg_stat_user_functions
// counts at the window's start and at its end, and the report gives the calls between the two and names
// track_functions as a difference from production. A server that tracks none gets no section.
func TestPGStatementsKeepsTheFunctionsCallsOfEachEdge(t *testing.T) {
	t.Parallel()
	synctest.Test(t, pgStatementsKeepsTheFunctionsCallsOfEachEdge)
}

func pgStatementsKeepsTheFunctionsCallsOfEachEdge(t *testing.T) {
	db := newFakePGStats()
	db.functionReadings = []pgFunctionsReading{
		{At: winStart, Tracked: "pl", Functions: []pgFunctionCalls{{"public.item_touch", 100, 900, 50}, {"public.unused", 7, 70, 70}}},
		{At: winStart.Add(time.Hour), Tracked: "pl", Functions: []pgFunctionCalls{{"public.item_new", 2, 30, 30}, {"public.item_touch", 160, 1500, 90.5}, {"public.unused", 7, 70, 70}}},
	}
	out, err := collectPGStatements(t.Context(), db, pgStatementsOptions{top: 10, interval: 5 * time.Second, window: 15 * time.Second,
		walEvery: time.Minute, windowStart: func() (time.Time, bool) { return time.Time{}, true }, lg: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	step := t.TempDir()
	if err := writeIndentedJSON(filepath.Join(step, pgStatementsFileName), out); err != nil {
		t.Fatal(err)
	}
	read := readStepFunctions(step)
	if read == nil || read.Start == nil || read.End == nil {
		t.Fatalf("the step's statements file gives the functions as %+v, want both edges", read)
	}
	var b strings.Builder
	renderFunctionsMarkdown(&b, read)
	for _, want := range []string{"A difference from production: the copy's Postgres sets `track_functions=pl`", "from 2026-12-01T12:00:00Z to 2026-12-01T13:00:00Z",
		"| public.item_touch | 60 | 600.0 | 40.5 |\n| public.item_new | 2 | 30.0 | 30.0 |\n"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the report's functions lack %q:\n%s", want, b.String())
		}
	}
	if strings.Contains(b.String(), "public.unused") {
		t.Errorf("the report names a function that the window never called:\n%s", b.String())
	}
	var none strings.Builder
	read.Start.Tracked = "none"
	if renderFunctionsMarkdown(&none, read); none.String() != "" {
		t.Errorf("a server that tracks no function has the section %q", none.String())
	}
}

// TestPGStatementsReadsTheWALFsyncsEachMinute: pg-statements reads the WAL's fsyncs at the window's
// start and then at each minute's edge counted from it, at its first lock read past the edge, and
// its file holds each minute from one read to the next, the first starting at the window's start.
func TestPGStatementsReadsTheWALFsyncsEachMinute(t *testing.T) {
	t.Parallel()
	synctest.Test(t, pgStatementsReadsTheWALFsyncsEachMinute)
}

func pgStatementsReadsTheWALFsyncsEachMinute(t *testing.T) {
	const every, interval = time.Minute, 7 * time.Second
	immediate := func() (time.Time, bool) { return time.Time{}, true }
	out, err := collectPGStatements(context.Background(), newFakePGStats(), pgStatementsOptions{
		top: 10, interval: interval, window: 6*every + interval, windowStart: immediate, walEvery: every, lg: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatalf("pg-statements: %v", err)
	}
	minutes := out.WALFsync.Minutes
	if out.WALFsync.Reason != "" || len(minutes) != 6 {
		t.Fatalf("the file holds %d minutes of WAL fsyncs and the reason %q, want 6 and none", len(minutes), out.WALFsync.Reason)
	}
	if !minutes[0].From.Equal(out.StartedAt) {
		t.Errorf("the first minute starts at %s, not at the window's start %s", minutes[0].From, out.StartedAt)
	}
	for i, m := range minutes {
		late := m.To.Sub(out.StartedAt) % every
		if late >= interval || m.Fsyncs != 10 || m.FsyncTimeMs != 250 || m.MeanMs == nil || *m.MeanMs != 25 {
			t.Errorf("minute %d ends %s past a minute's edge from the window's start, with %d fsyncs of %g ms (mean %v); want less than %s past one, 10 fsyncs of 250 ms, mean 25",
				i, late, m.Fsyncs, m.FsyncTimeMs, m.MeanMs, interval)
		}
		if i > 0 && !m.From.Equal(minutes[i-1].To) {
			t.Errorf("minute %d starts at %s, not where minute %d ended (%s)", i, m.From, i-1, minutes[i-1].To)
		}
	}
}
