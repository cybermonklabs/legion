package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const pgLogFixture = `2026-12-01 11:59:58.100 UTC [70] LOG:  duration: 3000.000 ms  statement: commit
2026-12-01 12:00:10.000 UTC [71] LOG:  connection received: host=10.0.0.1 port=5432
2026-12-01 12:00:12.500 UTC [71] dispatch LOG:  duration: 1500.250 ms  statement: COMMIT
2026-12-01 12:00:30.000 UTC [72] LOG:  duration: 999.999 ms  statement: commit
2026-12-01 12:01:05.000 UTC [73] LOG:  duration: 2100.000 ms  execute <unnamed>: 
	  insert into events (id, body)
	  values ($1, $2)
2026-12-01 12:01:05.000 UTC [73] DETAIL:  Parameters: $1 = '1', $2 = 'commit'
2026-12-01 12:01:40.000 UTC [74]  LOG:  duration: 1200.000 ms  execute stmtcache_1: /* outbox */ INSERT INTO outbox VALUES ($1)
2026-12-01 12:02:00.000 UTC [75] LOG:  duration: 4000.000 ms  statement: commit
2026-12-01 12:02:20.000 UTC [76] LOG:  duration: 1000.000 ms  execute <unnamed>: update documents set body = $1
2026-12-01 12:03:00.000 UTC [77] LOG:  duration: 1300.000 ms  execute <unnamed>: -- the lease sweep
	delete from leases where expires_at < now()
2026-12-01 12:03:30.000 UTC [78] LOG:  duration: 5000.000 ms  parse <unnamed>: select 1
2026-12-01 12:03:40.000 UTC [78] LOG:  duration: 1700.000 ms  execute <unnamed>: (select id from issues) union (select id from comments)
2026-12-01 12:04:10.000 UTC [79] LOG:  duration: 2500.000 ms  statement: vacuum analyze events
2026-12-01 12:04:50.000 UTC [80] LOG:  process 80 still waiting for ShareLock on transaction 5 after 1000.000 ms
2026-12-01 12:05:00.000 UTC [81] LOG:  duration: 9000.000 ms  statement: commit
`

// TestSlowStatementsCountTheWindowsStatementsOfASecondOrMore: from a postgres.log of the copy's
// Postgres (log_min_duration_statement's duration lines, with and without an application name in
// the prefix), the window's COMMITs of 1 s or more and its other statements of 1 s or more by their
// first word are counted, each with its highest duration and the minutes they ended in. A statement
// whose first word is on the line after its duration line, or after a comment, is still counted by
// that word; a COMMIT of 999.999 ms, a parse phase, a DETAIL line naming commit, and statements that
// ended before the window or at its end are not.
func TestSlowStatementsCountTheWindowsStatementsOfASecondOrMore(t *testing.T) {
	t.Parallel()
	ws := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	minute := func(m int) time.Time { return ws.Add(time.Duration(m) * time.Minute) }
	s, err := readPGSlowStatements(strings.NewReader(pgLogFixture), ws, ws.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("the fixture was not read: %v", err)
	}
	want := map[string]pgSlowCount{
		slowVerbCommit: {Count: 2, MaxMs: 4000, Minutes: []time.Time{minute(0), minute(2)}},
		"insert":       {Count: 2, MaxMs: 2100, Minutes: []time.Time{minute(1)}},
		"update":       {Count: 1, MaxMs: 1000, Minutes: []time.Time{minute(2)}},
		"delete":       {Count: 1, MaxMs: 1300, Minutes: []time.Time{minute(3)}},
		"select":       {Count: 1, MaxMs: 1700, Minutes: []time.Time{minute(3)}},
		slowVerbOther:  {Count: 1, MaxMs: 2500, Minutes: []time.Time{minute(4)}},
	}
	got := map[string]pgSlowCount{slowVerbCommit: s.Commits}
	for verb, c := range s.Verbs {
		got[verb] = *c
	}
	for verb, w := range want {
		g := got[verb]
		if g.Count != w.Count || g.MaxMs != w.MaxMs || !slices.EqualFunc(g.Minutes, w.Minutes, time.Time.Equal) {
			t.Errorf("%s: %d statements, highest %g ms, in the minutes %v; want %d, highest %g ms, in %v", verb, g.Count, g.MaxMs, g.Minutes, w.Count, w.MaxMs, w.Minutes)
		}
	}
	if len(got) != len(want) {
		t.Errorf("the reading holds the verbs %v, want %v", sortedKeys(got), sortedKeys(want))
	}
}

// TestSlowStatementsRefuseALogStampedOutsideUTC: the window's minutes are UTC, and Postgres stamps
// its log in log_timezone's abbreviation, whose offset the log does not give; a log stamped in
// another zone is refused by its line, so its statements are not set in the wrong minutes.
func TestSlowStatementsRefuseALogStampedOutsideUTC(t *testing.T) {
	t.Parallel()
	ws := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	log := "2026-12-01 12:00:12.500 UTC [71] LOG:  duration: 1500.250 ms  statement: commit\n" +
		"2026-12-01 13:00:12.500 CET [72] LOG:  duration: 1500.250 ms  statement: commit\n"
	_, err := readPGSlowStatements(strings.NewReader(log), ws, ws.Add(5*time.Minute))
	if err == nil || !strings.Contains(err.Error(), "line 2") || !strings.Contains(err.Error(), `"CET"`) {
		t.Errorf("a log stamped in CET answered %v, want a refusal naming line 2 and its zone", err)
	}
	s := readStepSlowStatements(t.TempDir(), ws, ws.Add(5*time.Minute))
	if !strings.Contains(s.Reason, "holds no "+pgLogFileName) {
		t.Errorf("a step with no %s reads %+v, want a reason naming it", pgLogFileName, s)
	}
}

// TestWindowSlowStatementsTakeTheSpansReasonWhenTheLogIsMissing: a window whose postgres.log
// cluster.sh did not save, as its follower of postgres-0's log ended early, has its slow statements
// unmeasured with the reason postgres-window.json gives, ungated; a step with neither file keeps the
// reason that names postgres.log, and a step with both counts the log's statements.
func TestWindowSlowStatementsTakeTheSpansReasonWhenTheLogIsMissing(t *testing.T) {
	t.Parallel()
	ws := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	why := "the follower of postgres-0's log ended before the stage's end"
	dir := t.TempDir()
	writeJudgeStepJSON(t, dir, pgStageSpanFile(pgWindowStage), pgStageSpan{Stage: pgWindowStage, From: ws, To: ws.Add(5 * time.Minute), Reason: why})
	ms := diskStallMeasures(readStepDiskStalls(dir, metaFile{}, ws, ws.Add(5*time.Minute)), nil, "", reportWindow{From: ws, To: ws.Add(5 * time.Minute)})
	for _, id := range []string{measureDBSlowCommits, "db.slow_writes.insert", "db.slow_writes.other"} {
		if m := measureByID(t, ms, id); m.Value != nil || m.Gated || m.State != measureUnmeasured || m.Reason != why {
			t.Errorf("%s is %+v, want it unmeasured and ungated with the reason %q", id, m, why)
		}
	}
	if s := readStepSlowStatements(t.TempDir(), ws, ws.Add(5*time.Minute)); !strings.Contains(s.Reason, "holds no "+pgLogFileName) {
		t.Errorf("a step with neither %s nor %s reads %+v, want a reason naming %s", pgLogFileName, pgStageSpanFile(pgWindowStage), s, pgLogFileName)
	}
	if err := os.WriteFile(filepath.Join(dir, pgLogFileName), []byte(pgLogFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := readStepSlowStatements(dir, ws, ws.Add(5*time.Minute)); s.Reason != "" || s.Commits.Count == 0 {
		t.Errorf("a step with %s beside a span's reason reads %+v, want the log's statements counted", pgLogFileName, s)
	}
}

// TestStageSlowStatementsCountTheStagesOwnSpan: the copy's and the seed's slow statements are
// counted from each stage's own log over the stage's own span (postgres-<stage>.json, which
// cluster.sh writes as the stage ends): of the fixture's statements, those that ended from 12:01 to
// before 12:03 alone, not the COMMITs before or the DELETE at its end. A stage whose log was not
// saved, or that left no span, has its lines unmeasured with the reason, ungated.
func TestStageSlowStatementsCountTheStagesOwnSpan(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	from := time.Date(2026, 12, 1, 12, 1, 0, 0, time.UTC)
	writeJudgeStepJSON(t, dir, pgStageSpanFile("copy"), pgStageSpan{Stage: "copy", From: from, To: from.Add(2 * time.Minute), Log: "postgres-copy.log"})
	if err := os.WriteFile(filepath.Join(dir, "postgres-copy.log"), []byte(pgLogFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	copyStage := readStepStageSlowStatements(dir, "copy")
	want := map[string]pgSlowCount{
		slowVerbCommit: {Count: 1, MaxMs: 4000, Minutes: []time.Time{from.Add(time.Minute)}},
		"insert":       {Count: 2, MaxMs: 2100, Minutes: []time.Time{from}},
		"update":       {Count: 1, MaxMs: 1000, Minutes: []time.Time{from.Add(time.Minute)}},
		"delete":       {Minutes: []time.Time{}}, "select": {Minutes: []time.Time{}}, slowVerbOther: {Minutes: []time.Time{}},
	}
	got := map[string]pgSlowCount{slowVerbCommit: copyStage.Slow.Commits}
	for verb, c := range copyStage.Slow.Verbs {
		got[verb] = *c
	}
	for verb, w := range want {
		if g := got[verb]; g.Count != w.Count || g.MaxMs != w.MaxMs || !slices.EqualFunc(g.Minutes, w.Minutes, time.Time.Equal) {
			t.Errorf("the copy's %s: %d statements, highest %g ms, in %v; want %d, highest %g ms, in %v", verb, g.Count, g.MaxMs, g.Minutes, w.Count, w.MaxMs, w.Minutes)
		}
	}

	writeJudgeStepJSON(t, dir, pgStageSpanFile("seed"), pgStageSpan{Stage: "seed", From: from, To: from.Add(time.Hour),
		Reason: "postgres-0 restarted during the stage (restartCount 0 to 1), so its log holds only the new container's lines"})
	ws := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ms := diskStallMeasures(readStepDiskStalls(dir, metaFile{}, ws, ws.Add(5*time.Minute)), nil, "", reportWindow{From: ws, To: ws.Add(5 * time.Minute)})
	for _, c := range []struct {
		id, in string
		value  *float64
	}{
		{"copy.db.slow_commits", "1 COMMITs of 1s or more ended in the copy stage from 2026-12-01T12:01:00Z to 2026-12-01T12:03:00Z, by postgres-copy.log's", new(1.0)},
		{"copy.db.slow_writes.insert", "in the minutes starting 2026-12-01T12:01:00Z", new(2.0)},
		{"seed.db.slow_commits", "postgres-0 restarted during the stage", nil},
		{"seed.db.slow_writes.other", "postgres-0 restarted during the stage", nil},
	} {
		m := measureByID(t, ms, c.id)
		valueOK := (m.Value == nil) == (c.value == nil) && (c.value == nil || *m.Value == *c.value)
		if !valueOK || m.Gated || !strings.Contains(m.Reason, c.in) || (c.value == nil) != (m.State == measureUnmeasured) {
			t.Errorf("%s is %+v, want the value %v, ungated, with a reason holding %q", c.id, m, c.value, c.in)
		}
	}
	if s := readStepStageSlowStatements(t.TempDir(), "copy"); !strings.Contains(s.Slow.Reason, "holds no postgres-copy.json") {
		t.Errorf("a step with no copy span reads %+v, want a reason naming postgres-copy.json", s)
	}
}
