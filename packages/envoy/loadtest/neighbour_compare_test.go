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

// TestNeighbourDatabaseTargetsSumToTheirGroups: each database a run starts carrying takes its CPU
// target in each minute by its group's rule for it alone, so a group's databases' CPU targets sum
// to the group's, as their block targets a second do; and it carries from the profile its mix's
// source, why and cover, its factor in each minute, and each write operation's statements and
// tuples in each minute at the multiple.
func TestNeighbourDatabaseTargetsSumToTheirGroups(t *testing.T) {
	p, _, err := runNeighbourTestProfile(t, writeNeighbourTestSeries(t, nil), storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	for _, g := range p.Groups {
		var cpu, disk, buffer neighbourMinutes
		for _, name := range g.Databases {
			d := neighbourDatabaseRunOf(profileDatabase(t, p, name), p.Instance)
			for m := range cpu {
				cpu[m], disk[m], buffer[m] = cpu[m]+d.CPUTarget[m], disk[m]+d.DiskTarget[m], buffer[m]+d.BufferCacheTarget[m]
			}
		}
		if g.CPUTarget.sum() == 0 {
			t.Fatalf("%s holds no CPU target to sum to", g.Name)
		}
		for m := range cpu {
			if !nearRel(cpu[m], g.CPUTarget[m]) || !nearRel(disk[m], g.DiskTarget[m]) || !nearRel(buffer[m], g.BufferCacheTarget[m]) {
				t.Errorf("%s's databases' targets in minute %d sum to %g CPU-s/s, %g and %g blocks a second, want the group's %g, %g and %g",
					g.Name, m, cpu[m], disk[m], buffer[m], g.CPUTarget[m], g.DiskTarget[m], g.BufferCacheTarget[m])
				break
			}
		}
	}
	broker := profileDatabase(t, p, "broker")
	if d := neighbourDatabaseRunOf(broker, p.Instance); d.Factor == nil || *d.Factor != broker.Mix.Factor || d.Source != broker.Source ||
		d.SourceWhy != broker.SourceWhy || d.OwnMixWorkShare != broker.OwnMixWorkShare {
		t.Errorf("broker's run starts as %+v, want its profile's factor, source, why and cover", d)
	}
	writing := 0
	for _, db := range p.Databases {
		if db.Writes == nil {
			continue
		}
		writing++
		d := neighbourDatabaseRunOf(db, p.Instance)
		if len(d.Writes) != len(db.Writes.Operations) {
			t.Errorf("%s's run starts with writes %+v, want each of its operations %+v", db.Name, d.Writes, db.Writes.Operations)
			continue
		}
		for i, op := range db.Writes.Operations {
			if w := d.Writes[i]; w.Operation != op.Operation || w.ProductionStatements != op.Statements || w.ProductionTuples != op.Tuples {
				t.Errorf("%s's %s run starts as %+v, want its profile's statements and tuples", db.Name, op.Operation, w)
			}
		}
	}
	if writing == 0 {
		t.Fatal("the profile holds no database that writes")
	}
}
