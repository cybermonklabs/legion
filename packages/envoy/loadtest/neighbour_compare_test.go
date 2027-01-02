package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestTheScheduleShareIsEachMinutesSentOverItsSchedule: a measured minute's share is the calls that
// returned without an error over the calls the schedule held for it, summed over every statement of
// every database; a minute that held none counts whole; the lowest minute's share is the one the
// decision reads, and the hour's sits beside it; a window's rows are its own minutes alone, each by
// its minute of the hour, so a short minute outside it voids nothing.
func TestTheScheduleShareIsEachMinutesSentOverItsSchedule(t *testing.T) {
	var a, b neighbourStatementRun
	for m := range 60 {
		a.Scheduled[m], a.Sent[m] = 100, 100
		b.Scheduled[m], b.Sent[m] = 100, 100
	}
	a.Scheduled[3], a.Sent[3], a.Errors[3] = 100, 90, 10
	b.Scheduled[3], b.Sent[3] = 100, 99
	a.Scheduled[9], a.Sent[9], b.Scheduled[9], b.Sent[9] = 0, 0, 0, 0
	minutes, lowest, hour := scheduleMinutes([]neighbourDatabaseRun{{Statements: []neighbourStatementRun{a}}, {Statements: []neighbourStatementRun{b}}}, 0, 60)
	if !near(minutes[3].SentShare, 189.0/200) || minutes[3].Errors != 10 || minutes[9].SentShare != 1 || !near(lowest, 189.0/200) || !near(hour, (11600.0+189)/11800) {
		t.Errorf("minute 3 sent %g with %d errors, minute 9 %g, lowest %g, hour %g; want 189 of 200, 10, 1, 189/200 and 11,789 of 11,800",
			minutes[3].SentShare, minutes[3].Errors, minutes[9].SentShare, lowest, hour)
	}
	if lowest >= neighbourMinuteSentFloor {
		t.Errorf("a minute at %g holds the floor of %g, want it under", lowest, neighbourMinuteSentFloor)
	}
	a.Scheduled[41], a.Sent[41] = 100, 50
	window, lowest, _ := scheduleMinutes([]neighbourDatabaseRun{{Statements: []neighbourStatementRun{a}}}, 2, 2)
	if len(window) != 2 || window[0].Minute != 2 || window[1].Minute != 3 || !near(lowest, 0.9) {
		t.Errorf("the window of minutes 2 and 3 holds rows %+v and a lowest share of %g, want minutes 2 and 3 and minute 3's 0.9", window, lowest)
	}
	if window, lowest, _ = scheduleMinutes([]neighbourDatabaseRun{{Statements: []neighbourStatementRun{a}}}, 39, 2); len(window) != 2 || window[0].Minute != 39 || lowest != 1 {
		t.Errorf("the window of minutes 39 and 40 holds rows %+v and a lowest share of %g, want minutes 39 and 40, both whole, minute 41's half outside it", window, lowest)
	}
}

const neighbourStoredText = "select token, coalesce(state, $2) from claims where project = $1 and generation > $3 and retired = $4 and kind in ($5 /*, ... */)"

// TestTheServerMinutesAreEachStatementsIncreaseByShape: each statement's server calls and mean time
// in a minute are the increase of its row between the readings at that minute's edges, found by
// the text pg_stat_statements stores for it in its test database alone; a statement new in a minute
// counts from zero; in a window from a start minute, the readings' first minute is that minute.
func TestTheServerMinutesAreEachStatementsIncreaseByShape(t *testing.T) {
	at := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	readings := []neighbourReadings{
		{At: at},
		{At: at.Add(time.Minute), Rows: []neighbourStatReading{
			{Database: "loadtest_neighbour_legion_infra", QueryID: 1, Calls: 40, ExecMs: 80, BlocksHit: 90, BlocksRead: 10, Query: neighbourStoredText},
			{Database: "loadtest_neighbour_legion_bet", QueryID: 1, Calls: 99, ExecMs: 99, Query: neighbourStoredText},
		}},
		{At: at.Add(2 * time.Minute), Rows: []neighbourStatReading{
			{Database: "loadtest_neighbour_legion_infra", QueryID: 1, Calls: 100, ExecMs: 260, BlocksHit: 480, BlocksRead: 20, Query: neighbourStoredText},
		}},
	}
	dbs := []neighbourDatabaseRun{{TestDatabase: "loadtest_neighbour_legion_infra", Statements: []neighbourStatementRun{
		{Text: "select token, coalesce(state, 'it''s') from claims\n\twhere project = $1 and generation > 0 and retired = false and kind in ('a', 'b', 'c')"}}}}
	serverMinutes(dbs, readings, 0)
	s := dbs[0].Statements[0]
	if s.ServerCalls == nil || s.ServerCalls[0] != 40 || s.ServerMeanMs[0] != 2 || s.ServerCalls[1] != 60 || s.ServerMeanMs[1] != 3 || s.ServerCalls[2] != 0 {
		t.Errorf("the server minutes are %v calls at %v ms, want 40 at 2 ms, then 60 at 3 ms, then none", s.ServerCalls, s.ServerMeanMs)
	}
	if s.ServerMeanBlocks != 5 || s.ServerBlocks == nil || s.ServerBlocks[0]+s.ServerBlocks[1] != 500 || s.ServerBlocks[1] == 0 {
		t.Errorf("a call touches %g blocks over the window, want the 500 of its 100 calls: 5", s.ServerMeanBlocks)
	}
	serverMinutes(dbs, readings, 40)
	s = dbs[0].Statements[0]
	if s.ServerCalls[0] != 0 || s.ServerCalls[40] != 40 || s.ServerMeanMs[40] != 2 || s.ServerCalls[41] != 60 || s.ServerMeanMs[41] != 3 {
		t.Errorf("from minute 40, the server minutes are %v calls at %v ms, want 40 at 2 ms in minute 40, then 60 at 3 ms in minute 41, and none before", s.ServerCalls, s.ServerMeanMs)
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

// TestTheNeighbourComparisonNamesEachTupleOnlyMinuteBesideItsSyntheticStatements: the comparison
// sets each operation's synthetic statements beside production's, and names each minute whose
// tuples had no statement, and only those.
func TestTheNeighbourComparisonNamesEachTupleOnlyMinuteBesideItsSyntheticStatements(t *testing.T) {
	payload, err := json.Marshal(map[string]any{
		"hour": storedTestHour, "multiple": 10,
		"databases": []any{map[string]any{
			"name": "legion_ossv",
			"writes": []any{map[string]any{
				"operation":             "DELETE",
				"production_statements": neighbourMinutes{7: 20, 8: 5},
				"production_tuples":     neighbourMinutes{0: 80, 7: 50, 59: 14700},
				"synthetic_statements":  [60]int64{0: 2, 59: 3},
				"sent":                  [60]int64{0: 2, 7: 19, 59: 3},
				"tuples_written":        [60]int64{0: 80, 7: 48, 59: 14700},
			}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var run neighbourFile
	if err := json.Unmarshal(payload, &run); err != nil {
		t.Fatal(err)
	}
	section := neighbourPostSection(t, renderNeighbourComparison(run, neighbourCPUFile{}), "legion_ossv")
	rows := neighbourPostMinuteRows(section)
	for _, want := range []struct {
		minute, production, synthetic, sent, tuples, written string
	}{
		{"0", "0", "2", "2", "80", "80"},
		{"7", "20", "0", "19", "50", "48"},
		{"8", "5", "0", "0", "0", "0"},
		{"59", "0", "3", "3", "14700", "14700"},
	} {
		found := false
		for _, row := range rows {
			if row["Minute"] != want.minute || row["DELETE statements ×10"] == "" {
				continue
			}
			found = true
			for name, value := range map[string]string{
				"DELETE statements ×10": want.production, "DELETE synthetic statements": want.synthetic,
				"DELETE sent": want.sent, "DELETE tuples ×10": want.tuples, "DELETE tuples written": want.written,
			} {
				if row[name] != value {
					t.Errorf("minute %s reports %s = %q, want %q", want.minute, name, row[name], value)
				}
			}
		}
		if !found {
			t.Errorf("the comparison has no write counts for minute %s:\n%s", want.minute, section)
		}
	}
	explained := map[string]bool{}
	for _, row := range rows {
		if row["Reason"] != "tuples with no statement of that operation; cause not measured" {
			continue
		}
		explained[row["Minute"]] = true
		production, synthetic, tuples := row["Production statements ×10"], row["Synthetic statements"], row["Tuples ×10"]
		if row["Operation"] != "DELETE" || production != "0" ||
			(row["Minute"] == "0" && (synthetic != "2" || tuples != "80")) ||
			(row["Minute"] == "59" && (synthetic != "3" || tuples != "14700")) {
			t.Errorf("tuple-only minute explanation has wrong counts: %v", row)
		}
	}
	if len(explained) != 2 || !explained["0"] || !explained["59"] {
		t.Errorf("the comparison explains tuple-only minutes %v, want only 0 and 59:\n%s", explained, section)
	}
	run.StartMinute, run.Minutes = 45, 15
	section = neighbourPostSection(t, renderNeighbourComparison(run, neighbourCPUFile{StartMinute: 45, Minutes: 15}), "legion_ossv")
	explained = map[string]bool{}
	for _, row := range neighbourPostMinuteRows(section) {
		if row["Reason"] != "tuples with no statement of that operation; cause not measured" {
			continue
		}
		explained[row["Minute"]] = true
	}
	if len(explained) != 1 || !explained["59"] {
		t.Errorf("window comparison explains tuple-only minutes %v, want minute 59 alone:\n%s", explained, section)
	}
}

func neighbourPostMinuteRows(section string) []map[string]string {
	var headers []string
	var rows []map[string]string
	for _, line := range strings.Split(section, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "|") {
			continue
		}
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if cells[0] == "Minute" {
			headers = cells
			continue
		}
		if len(cells) != len(headers) || strings.Trim(cells[0], "-:") == "" {
			continue
		}
		row := map[string]string{}
		for i, name := range headers {
			row[name] = cells[i]
		}
		rows = append(rows, row)
	}
	return rows
}
