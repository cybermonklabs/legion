package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// neighbourAddedTestAnswer is PostgreSQL 18.7's answer for a join of three rows whose text it reads out of
// line, with track_io_timing on and the blocks not all in memory.
const neighbourAddedTestAnswer = `[
  {
    "Plan": {
      "Node Type": "Nested Loop",
      "Parallel Aware": false,
      "Async Capable": false,
      "Join Type": "Inner",
      "Startup Cost": 0.56,
      "Total Cost": 33.27,
      "Plan Rows": 3,
      "Plan Width": 18,
      "Actual Rows": 3.00,
      "Actual Loops": 1,
      "Disabled": false,
      "Inner Unique": false,
      "Shared Hit Blocks": 9,
      "Shared Read Blocks": 6,
      "Shared Dirtied Blocks": 0,
      "Shared Written Blocks": 0,
      "Local Hit Blocks": 0,
      "Local Read Blocks": 0,
      "Local Dirtied Blocks": 0,
      "Local Written Blocks": 0,
      "Temp Read Blocks": 0,
      "Temp Written Blocks": 0,
      "Shared I/O Read Time": 0.055,
      "Shared I/O Write Time": 0.000,
      "Local I/O Read Time": 0.000,
      "Local I/O Write Time": 0.000,
      "Temp I/O Read Time": 0.000,
      "Temp I/O Write Time": 0.000,
      "Plans": [
        {
          "Node Type": "Index Scan",
          "Parent Relationship": "Outer",
          "Parallel Aware": false,
          "Async Capable": false,
          "Scan Direction": "Forward",
          "Index Name": "notes_pkey",
          "Relation Name": "notes",
          "Alias": "n",
          "Startup Cost": 0.28,
          "Total Cost": 8.34,
          "Plan Rows": 3,
          "Plan Width": 31,
          "Actual Rows": 3.00,
          "Actual Loops": 1,
          "Disabled": false,
          "Index Cond": "((id >= 7) AND (id <= 9))",
          "Rows Removed by Index Recheck": 0,
          "Index Searches": 1,
          "Shared Hit Blocks": 3,
          "Shared Read Blocks": 3,
          "Shared Dirtied Blocks": 0,
          "Shared Written Blocks": 0,
          "Local Hit Blocks": 0,
          "Local Read Blocks": 0,
          "Local Dirtied Blocks": 0,
          "Local Written Blocks": 0,
          "Temp Read Blocks": 0,
          "Temp Written Blocks": 0,
          "Shared I/O Read Time": 0.028,
          "Shared I/O Write Time": 0.000,
          "Local I/O Read Time": 0.000,
          "Local I/O Write Time": 0.000,
          "Temp I/O Read Time": 0.000,
          "Temp I/O Write Time": 0.000
        },
        {
          "Node Type": "Index Scan",
          "Parent Relationship": "Inner",
          "Parallel Aware": false,
          "Async Capable": false,
          "Scan Direction": "Forward",
          "Index Name": "tags_note_id_idx",
          "Relation Name": "tags",
          "Alias": "t",
          "Startup Cost": 0.28,
          "Total Cost": 8.30,
          "Plan Rows": 1,
          "Plan Width": 32,
          "Actual Rows": 1.00,
          "Actual Loops": 3,
          "Disabled": false,
          "Index Cond": "(note_id = n.id)",
          "Rows Removed by Index Recheck": 0,
          "Filter": "((n.label || tag) <> '\"Shared Hit Blocks\": 9, \"Serialization\": {'::text)",
          "Rows Removed by Filter": 0,
          "Index Searches": 3,
          "Shared Hit Blocks": 6,
          "Shared Read Blocks": 3,
          "Shared Dirtied Blocks": 0,
          "Shared Written Blocks": 0,
          "Local Hit Blocks": 0,
          "Local Read Blocks": 0,
          "Local Dirtied Blocks": 0,
          "Local Written Blocks": 0,
          "Temp Read Blocks": 0,
          "Temp Written Blocks": 0,
          "Shared I/O Read Time": 0.027,
          "Shared I/O Write Time": 0.000,
          "Local I/O Read Time": 0.000,
          "Local I/O Write Time": 0.000,
          "Temp I/O Read Time": 0.000,
          "Temp I/O Write Time": 0.000
        }
      ]
    },
    "Planning": {
      "Shared Hit Blocks": 149,
      "Shared Read Blocks": 71,
      "Shared Dirtied Blocks": 1,
      "Shared Written Blocks": 1,
      "Local Hit Blocks": 0,
      "Local Read Blocks": 0,
      "Local Dirtied Blocks": 0,
      "Local Written Blocks": 0,
      "Temp Read Blocks": 0,
      "Temp Written Blocks": 0,
      "Shared I/O Read Time": 0.845,
      "Shared I/O Write Time": 0.063,
      "Local I/O Read Time": 0.000,
      "Local I/O Write Time": 0.000,
      "Temp I/O Read Time": 0.000,
      "Temp I/O Write Time": 0.000
    },
    "Planning Time": 1.958,
    "Triggers": [
    ],
    "Serialization": {
      "Output Volume": 19,
      "Format": "binary",
      "Shared Hit Blocks": 4,
      "Shared Read Blocks": 5,
      "Shared Dirtied Blocks": 0,
      "Shared Written Blocks": 0,
      "Local Hit Blocks": 0,
      "Local Read Blocks": 0,
      "Local Dirtied Blocks": 0,
      "Local Written Blocks": 0,
      "Temp Read Blocks": 0,
      "Temp Written Blocks": 0,
      "Shared I/O Read Time": 0.073,
      "Shared I/O Write Time": 0.000,
      "Local I/O Read Time": 0.000,
      "Local I/O Write Time": 0.000,
      "Temp I/O Read Time": 0.000,
      "Temp I/O Write Time": 0.000
    },
    "Execution Time": 0.338
  }
]`

// TestAnAddedReadsAnswerGivesItsFigures: the blocks and the I/O time are the top node's and the
// serialization's together, no node's under it and not the planning's, which stands apart; an answer that
// lacks a figure is refused by the figure's name, and one of a server that times no I/O holds none.
func TestAnAddedReadsAnswerGivesItsFigures(t *testing.T) {
	got, err := parseNeighbourAdded([]byte(neighbourAddedTestAnswer), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		what      string
		got, want float64
	}{{"execution time", got.ms, 0.338}, {"I/O time", got.ioMs, 0.128}, {"planning time", got.planMs, 1.958}, {"blocks", got.blocks, 24},
		{"planning's blocks", got.planBlocks, 220}, {"rows", got.rows, 3}, {"output bytes", got.bytes, 19 * 1024}} {
		if !nearRel(c.got, c.want) {
			t.Errorf("its %s is %g, want %g", c.what, c.got, c.want)
		}
	}
	untimed := strings.NewReplacer("I/O Read Time", "gone", "I/O Write Time", "gone").Replace(neighbourAddedTestAnswer)
	if got, err := parseNeighbourAdded([]byte(untimed), false); err != nil || got.ioMs != 0 || got.blocks != 24 {
		t.Errorf("the answer of a server that times no I/O gives %+v (%v), want its 24 blocks and no I/O time", got, err)
	}
	for _, c := range []struct{ answer, lacks string }{
		{untimed, "Shared I/O Read Time"},
		{strings.ReplaceAll(neighbourAddedTestAnswer, `"Serialization": {`, `"Other": {`), "Serialization"},
		{strings.ReplaceAll(neighbourAddedTestAnswer, `"Execution Time"`, `"Other"`), "Execution Time"},
		{strings.ReplaceAll(neighbourAddedTestAnswer, `"Actual Rows"`, `"Other"`), "Actual Rows"},
	} {
		if _, err := parseNeighbourAdded([]byte(c.answer), true); err == nil || !strings.Contains(err.Error(), c.lacks) {
			t.Errorf("an answer without %s gave %v, want a refusal that names it", c.lacks, err)
		}
	}
}

// TestTheAddedReadsOfAMinuteAreSpreadAmongItsCalls: each part of a minute holds its share of them, so the
// two forms run beside each other and not one after the other.
func TestTheAddedReadsOfAMinuteAreSpreadAmongItsCalls(t *testing.T) {
	for _, c := range []struct{ n, added, part, inPart int }{{160, 60, 8, 3}, {40, 0, 10, 0}, {40, 40, 10, 10}, {90, 30, 3, 1}} {
		for start := 0; start < c.n; start += c.part {
			in := 0
			for i := start; i < start+c.part; i++ {
				if neighbourAddedAt(i, c.n, c.added) {
					in++
				}
			}
			if in != c.inPart {
				t.Errorf("of %d calls with %d added, calls %d to %d hold %d added, want %d", c.n, c.added, start, start+c.part-1, in, c.inPart)
			}
		}
	}
}

// TestAnAddedReadTouchesWhatItsPlainFormDoes: for the same argument, the blocks and rows in an added read's
// answer are those that the server's own table counters give for the plain read, blocks of values out of
// line too, which the server reads only as it writes the rows.
func TestAnAddedReadTouchesWhatItsPlainFormDoes(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, shapeTestAdmin(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, sql := range []string{"drop schema if exists neighbour_added_test cascade", "create schema neighbour_added_test", "set search_path = neighbour_added_test",
		"create table notes (id bigint primary key, issue bigint not null, body text not null)", "alter table notes alter column body set storage external",
		"insert into notes select g, g / 5, repeat(md5(g::text), 200) from generate_series(1, 2000) g", "create index on notes (issue)", "analyze notes"} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	defer conn.Exec(ctx, "drop schema neighbour_added_test cascade")
	var timing string
	if err := conn.QueryRow(ctx, "show track_io_timing").Scan(&timing); err != nil {
		t.Fatal(err)
	}
	const text = "select id, body from notes where issue = $1"
	args := []any{int64(77)}
	touched := func(run func()) int64 {
		t.Helper()
		counters := func() (blocks int64) {
			t.Helper()
			if _, err := conn.Exec(ctx, "select pg_stat_force_next_flush()"); err != nil {
				t.Fatal(err)
			}
			if err := conn.QueryRow(ctx, `select heap_blks_read + heap_blks_hit + idx_blks_read + idx_blks_hit + toast_blks_read + toast_blks_hit + tidx_blks_read + tidx_blks_hit
				from pg_statio_user_tables where schemaname = 'neighbour_added_test' and relname = 'notes'`).Scan(&blocks); err != nil {
				t.Fatal(err)
			}
			return blocks
		}
		before := counters()
		run()
		return counters() - before
	}
	var rows int64
	plain := func() {
		tag, err := discardRows(ctx, conn, text, args)
		if err != nil {
			t.Fatal(err)
		}
		rows = tag.RowsAffected()
	}
	var got neighbourAddedRead
	added := func() {
		if got, err = explainNeighbourRead(ctx, conn, neighbourAddedPrefix+text, args, timing == "on"); err != nil {
			t.Fatal(err)
		}
	}
	for range neighbourValuePlans + 1 {
		plain()
		added()
	}
	want, ran := touched(plain), touched(added)
	if rows != 5 || want < 15 {
		t.Fatalf("the plain read returned %d rows and touched %d blocks, want 5 rows and the blocks of their texts out of line", rows, want)
	}
	if int64(got.blocks) != want || ran != want || int64(got.rows) != rows {
		t.Errorf("the added read answers %g blocks and %g rows and touched %d; the plain one touched %d and returned %d", got.blocks, got.rows, ran, want, rows)
	}
	if got.bytes < 5*6400 || got.bytes > 5*6400+2048 || got.ms <= 0 || got.planMs <= 0 {
		t.Errorf("the added read wrote %g bytes in %g ms after %g ms of planning, want the 32,000 of its texts and a little, and both times", got.bytes, got.ms, got.planMs)
	}
}

// neighbourFormsTest is a daemon's test database whose reads write down the form that the server ran each in.
func neighbourFormsTest(t *testing.T, statements ...neighbourStatement) (neighbourProfile, string, func(string) string, func(statement string) (plain, added int64)) {
	t.Helper()
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	profile.Databases[0].Statements, profile.Databases[0].Writes = statements, nil
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	dsn, err := neighbourDSN(admin, neighbourTestDatabase(name("legion_infra")))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(ctx) })
	if _, err := conn.Exec(ctx, `create table forms (statement text not null, added boolean not null);
		create table notes (id bigint primary key, body text not null);
		alter table notes alter column body set storage external;
		insert into notes select g, repeat(md5(g::text), 200) from generate_series(1, 2000) g;
		create function note_form(statement text) returns integer volatile language plpgsql as $$ begin
			insert into forms values (statement, current_query() like 'explain %');
			return 1;
		end $$;
		create function refuse_added() returns integer volatile language plpgsql as $$ begin
			if current_query() like 'explain %' then raise exception 'no added read here'; end if;
			return 1;
		end $$;
		analyze notes`); err != nil {
		t.Fatal(err)
	}
	return profile, admin, name, func(statement string) (plain, added int64) {
		t.Helper()
		if err := conn.QueryRow(ctx, "select count(*) filter (where not added), count(*) filter (where added) from forms where statement = $1", statement).Scan(&plain, &added); err != nil {
			t.Fatal(err)
		}
		return plain, added
	}
}

// TestTheReadsAboveProductionsCallsSendNoRows: a read that the profile has serialize, at 1.6 times
// production's calls, is sent plain as often as production sends it, and the server runs the rest whole
// without sending a row, by the server's own note of each; a minute at or below production's calls is
// plain, and so is every call of a read without serialize. The record counts both forms as sent and holds
// the added ones' figures.
func TestTheReadsAboveProductionsCallsSendNoRows(t *testing.T) {
	calls, production := everyNeighbourMinute(32), everyNeighbourMinute(20)
	calls[3] = 15
	profile, admin, name, formsOf := neighbourFormsTest(t,
		neighbourStatement{Hash: "raised", Calls: calls, ProductionCalls: &production, Serialize: true, Text: "select note_form('raised'), body from notes where id = $1"},
		neighbourStatement{Hash: "unmarked", Calls: calls, ProductionCalls: &production, Text: "select note_form('unmarked'), body from notes where id = $1"})
	const minutes = 10
	f, err := driveNeighbours(context.Background(), neighbourDriveOptions{dsn: admin, profile: profile, only: []string{name("legion_infra")}, duration: minutes * neighbourTestMinute,
		minutes: minutes, minute: neighbourTestMinute, conns: 4, inFlight: neighbourTestNoDrop, seed: 7, logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	if plain, added := formsOf("raised"); plain != 9*20+15 || added != 9*12 {
		t.Errorf("the server ran %d plain reads and %d added ones, want production's 195 and the 108 above them", plain, added)
	}
	if plain, added := formsOf("unmarked"); plain != 9*32+15 || added != 0 {
		t.Errorf("of a read without serialize the server ran %d plain calls and %d added ones, want all 303 plain", plain, added)
	}
	infra := drivenDatabase(t, f, name("legion_infra"))
	raised, unmarked := drivenStatement(t, infra, "raised"), drivenStatement(t, infra, "unmarked")
	for m := range 60 {
		sent, added := int64(calls[m]), 12.0
		if m == 3 {
			added = 0
		}
		if m >= minutes {
			sent, added = 0, 0
		}
		if raised.Sent[m] != sent || raised.AddedCalls[m] != added || raised.AddedRows[m] != added || unmarked.Sent[m] != sent || unmarked.AddedCalls[m] != 0 {
			t.Errorf("minute %d records %d calls, %g of them added with %g rows, and %d and %g without serialize; want %d and %g with a row each, and %d and none",
				m, raised.Sent[m], raised.AddedCalls[m], raised.AddedRows[m], unmarked.Sent[m], unmarked.AddedCalls[m], sent, added, sent)
		}
		if ran := added > 0; (raised.AddedMeanMs[m] > 0) != ran || (raised.AddedPlanMeanMs[m] > 0) != ran || raised.AddedBytes[m] < added*6400 || raised.AddedBytes[m] > added*8192 || raised.AddedBlocks[m] < added*4 {
			t.Errorf("minute %d records %g added reads of %g ms after %g ms of planning, with %g bytes and %g blocks in all; want figures of each read of 6,400 bytes out of line, and none where none ran",
				m, raised.AddedCalls[m], raised.AddedMeanMs[m], raised.AddedPlanMeanMs[m], raised.AddedBytes[m], raised.AddedBlocks[m])
		}
	}
	if !nearRel(raised.AddedMeanBlocks, raised.AddedBlocks.sum()/108) || !raised.Serialize || unmarked.Serialize || f.ScheduleLowestMinuteShare != 1 {
		t.Errorf("an added read touches %g blocks of %g in all, serialize is recorded %t and %t, and the lowest minute sent %g; want their mean, true and false, and 1",
			raised.AddedMeanBlocks, raised.AddedBlocks.sum(), raised.Serialize, unmarked.Serialize, f.ScheduleLowestMinuteShare)
	}
}

// TestAnAddedReadThatFailsIsAnUnansweredCall: it counts as an error of its minute, as a plain call does, and
// not among the added calls that the server answered.
func TestAnAddedReadThatFailsIsAnUnansweredCall(t *testing.T) {
	production := everyNeighbourMinute(20)
	profile, admin, name, _ := neighbourFormsTest(t,
		neighbourStatement{Hash: "raised", Calls: everyNeighbourMinute(32), ProductionCalls: &production, Serialize: true, Text: "select refuse_added(), body from notes where id = $1"})
	f, err := driveNeighbours(context.Background(), neighbourDriveOptions{dsn: admin, profile: profile, only: []string{name("legion_infra")}, duration: 5 * neighbourTestMinute,
		minutes: 5, minute: neighbourTestMinute, conns: 4, inFlight: neighbourTestNoDrop, seed: 7, logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	s := drivenStatement(t, drivenDatabase(t, f, name("legion_infra")), "raised")
	if s.Sent[2] != 20 || s.Errors[2] != 12 || s.AddedCalls.sum() != 0 || !strings.Contains(s.FirstError, "no added read here") || !nearRel(f.ScheduleLowestMinuteShare, 20.0/32) {
		t.Errorf("minute 2 records %d calls answered and %d failed (%s), %g added in all, at a lowest share of %g; want 20, 12, none and 20 of 32",
			s.Sent[2], s.Errors[2], s.FirstError, s.AddedCalls.sum(), f.ScheduleLowestMinuteShare)
	}
}

// TestAStatementOutsideTheWindowTakesItsTimeFromTheWarmUp: the warm-up runs every statement at its hour's
// mean, so one whose calls fall in no measured minute has figures of the warm-up alone: the plain calls by
// the server's counters at the window's first edge less those at the schedule's start, and the added ones by
// their answers, none of them sent after the window. The server's own row for the explains is no plain call
// of the statement.
func TestAStatementOutsideTheWindowTakesItsTimeFromTheWarmUp(t *testing.T) {
	const text = "select note_form('later'), body from notes where id = $1"
	production := neighbourMinutes{30: 20 * 60}
	profile, admin, name, formsOf := neighbourFormsTest(t,
		neighbourStatement{Hash: "later", Calls: neighbourMinutes{30: 32 * 60}, ProductionCalls: &production, Serialize: true, Text: text},
		neighbourStatement{Hash: "never", ProductionCalls: &neighbourMinutes{}, Serialize: true, Text: "select body from notes where id = $1"})
	reads := 0
	f, err := driveNeighbours(context.Background(), neighbourDriveOptions{dsn: admin, profile: profile, only: []string{name("legion_infra")},
		warmup: 4 * neighbourTestMinute, duration: 7 * neighbourTestMinute, minutes: 2, minute: neighbourTestMinute, conns: 4, inFlight: neighbourTestNoDrop, seed: 7,
		logger: log.New(io.Discard, "", 0), readings: func(context.Context, *pgx.Conn) (neighbourReadings, error) {
			reads++
			row := neighbourStatReading{Database: neighbourTestDatabase(name("legion_infra")), QueryID: 1, Query: text, Calls: 5, ExecMs: 10}
			if reads > 1 {
				row.Calls, row.ExecMs = 85, 250
			}
			explains := neighbourStatReading{Database: row.Database, QueryID: 2, Query: neighbourAddedPrefix + text, Calls: int64(1000 * reads), ExecMs: float64(9000 * reads)}
			return neighbourReadings{Rows: []neighbourStatReading{row, explains}}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	if !f.ServerStatements {
		t.Fatalf("the drive read no counters: %s", f.ServerNote)
	}
	infra := drivenDatabase(t, f, name("legion_infra"))
	s := drivenStatement(t, infra, "later")
	if plain, added := formsOf("later"); plain != 5*20 || added != 5*12 || s.WarmupAddedCalls != 4*12 || s.WarmupAddedMeanMs <= 0 || s.WarmupAddedPlanMeanMs <= 0 {
		t.Errorf("the 4 minutes of warm-up and the one after the window ran %d plain reads and %d added ones, and the warm-up's record is %g of %g ms after %g ms of planning; want 20 and 12 a minute, the warm-up's 48 and both times",
			plain, added, s.WarmupAddedCalls, s.WarmupAddedMeanMs, s.WarmupAddedPlanMeanMs)
	}
	if s.WarmupCalls != 80 || s.WarmupMeanMs != 3 {
		t.Errorf("the warm-up records %g plain calls of %g ms, want the counters' 80 of 3 ms", s.WarmupCalls, s.WarmupMeanMs)
	}
	if s.ServerCalls.sum() != 0 || s.AddedCalls.sum() != 0 || s.Sent != [60]int64{} {
		t.Errorf("the window records %g plain calls and %g added of a statement that runs in none of its minutes (%v sent), want none", s.ServerCalls.sum(), s.AddedCalls.sum(), s.Sent)
	}
	b, err := json.Marshal(drivenStatement(t, infra, "never"))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"warmup_`, `"added_`} {
		if strings.Contains(string(b), field) {
			t.Errorf("a statement that never ran has %s fields, want them left out: %s", field, b)
		}
	}
}

// TestTheDriveRefusesASerializedReadWithoutProductionsCalls: without them no call can be told from
// production's, and a drive that took a figure of its own would send rows that production never sends.
func TestTheDriveRefusesASerializedReadWithoutProductionsCalls(t *testing.T) {
	profile, admin, name, _ := neighbourFormsTest(t,
		neighbourStatement{Hash: "raised", Origin: neighbourSourceOwn, Calls: everyNeighbourMinute(32), Serialize: true, Text: "select body from notes where id = $1"})
	_, err := driveNeighbours(context.Background(), neighbourDriveOptions{dsn: admin, profile: profile, only: []string{name("legion_infra")}, duration: neighbourTestMinute,
		minute: neighbourTestMinute, conns: 1, inFlight: 1, logger: log.New(io.Discard, "", 0)})
	if err == nil || !strings.Contains(err.Error(), "production_calls") || !strings.Contains(err.Error(), "statement raised") {
		t.Errorf("the drive answered %v, want a refusal that names production_calls and the statement", err)
	}
}
