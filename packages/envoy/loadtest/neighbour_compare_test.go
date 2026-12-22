package main

import (
	"testing"
	"time"
)

// TestTheScheduleShareIsEachMinutesSentOverItsSchedule: a measured minute's share is the calls that
// returned without an error over the calls the schedule held for it, summed over every statement of
// every database; a minute that held none counts whole; the lowest minute's share is the one the
// decision reads, and the hour's sits beside it.
func TestTheScheduleShareIsEachMinutesSentOverItsSchedule(t *testing.T) {
	var a, b neighbourStatementRun
	for m := range 60 {
		a.Scheduled[m], a.Sent[m] = 100, 100
		b.Scheduled[m], b.Sent[m] = 100, 100
	}
	a.Scheduled[3], a.Sent[3], a.Errors[3] = 100, 90, 10
	b.Scheduled[3], b.Sent[3] = 100, 99
	a.Scheduled[9], a.Sent[9], b.Scheduled[9], b.Sent[9] = 0, 0, 0, 0
	minutes, lowest, hour := scheduleMinutes([]neighbourDatabaseRun{{Statements: []neighbourStatementRun{a}}, {Statements: []neighbourStatementRun{b}}})
	if !near(minutes[3].SentShare, 189.0/200) || minutes[3].Errors != 10 || minutes[9].SentShare != 1 || !near(lowest, 189.0/200) || !near(hour, (11600.0+189)/11800) {
		t.Errorf("minute 3 sent %g with %d errors, minute 9 %g, lowest %g, hour %g; want 189 of 200, 10, 1, 189/200 and 11,789 of 11,800",
			minutes[3].SentShare, minutes[3].Errors, minutes[9].SentShare, lowest, hour)
	}
	if lowest >= neighbourMinuteSentFloor {
		t.Errorf("a minute at %g holds the floor of %g, want it under", lowest, neighbourMinuteSentFloor)
	}
}

// neighbourStoredText is a statement as pg_stat_statements stores it after the drive sent it with
// a constant in it: the constant becomes a parameter numbered after the statement's own.
const neighbourStoredText = "select token from claims where project = $1 and generation > $2"

// TestTheServerMinutesAreEachStatementsIncreaseByShape: each statement's server calls and mean time
// in a minute are the increase of its row between the readings at that minute's edges, found by
// the text pg_stat_statements stores for it in its test database alone; a statement new in a minute
// counts from zero.
func TestTheServerMinutesAreEachStatementsIncreaseByShape(t *testing.T) {
	at := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	readings := []neighbourReadings{
		{At: at},
		{At: at.Add(time.Minute), Rows: []neighbourStatReading{
			{Database: "loadtest_neighbour_legion_infra", QueryID: 1, Calls: 40, ExecMs: 80, Query: neighbourStoredText},
			{Database: "loadtest_neighbour_legion_bet", QueryID: 1, Calls: 99, ExecMs: 99, Query: neighbourStoredText},
		}},
		{At: at.Add(2 * time.Minute), Rows: []neighbourStatReading{
			{Database: "loadtest_neighbour_legion_infra", QueryID: 1, Calls: 100, ExecMs: 260, Query: neighbourStoredText},
		}},
	}
	dbs := []neighbourDatabaseRun{{TestDatabase: "loadtest_neighbour_legion_infra", Statements: []neighbourStatementRun{
		{Text: "select token from claims where project = $1 and generation > 0"}}}}
	serverMinutes(dbs, readings)
	s := dbs[0].Statements[0]
	if s.ServerCalls == nil || s.ServerCalls[0] != 40 || s.ServerMeanMs[0] != 2 || s.ServerCalls[1] != 60 || s.ServerMeanMs[1] != 3 || s.ServerCalls[2] != 0 {
		t.Errorf("the server minutes are %v calls at %v ms, want 40 at 2 ms, then 60 at 3 ms, then none", s.ServerCalls, s.ServerMeanMs)
	}
}
