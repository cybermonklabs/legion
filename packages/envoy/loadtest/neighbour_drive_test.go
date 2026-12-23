package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// neighbourTestMinute is a test schedule's minute: the drive's hour of 60 of them takes 3 s.
const neighbourTestMinute = 50 * time.Millisecond

// neighbourTestNoDrop is an in-flight bound no test schedule reaches. A schedule the scheduler
// wakes late sends every call it owes at once, and at 50 ms a minute a stall of 100 ms owes two
// minutes' calls, past any bound sized for one minute, so a test that proves each minute is sent
// whole takes this one; TestTheNeighbourDriveNamesAMinuteItCouldNotSend proves the bound's drops.
const neighbourTestNoDrop = 1 << 20

// neighbourTestDrive drives profile's databases seeded on admin with one test minute of warm-up
// and the measured hour, and answers neighbour.json.
func neighbourTestDrive(t *testing.T, admin string, profile neighbourProfile, inFlight int64, only ...string) neighbourFile {
	t.Helper()
	return neighbourTestDriveOf(t, admin, profile, inFlight, false, only...)
}

// neighbourTestDriveOf is neighbourTestDrive, of the writes alone where writesOnly says so.
func neighbourTestDriveOf(t *testing.T, admin string, profile neighbourProfile, inFlight int64, writesOnly bool, only ...string) neighbourFile {
	t.Helper()
	f, err := driveNeighbours(context.Background(), neighbourDriveOptions{dsn: admin, profile: profile, profileSHA256: "sha", only: only, writesOnly: writesOnly,
		warmup: 4 * neighbourTestMinute, duration: 64 * neighbourTestMinute, minute: neighbourTestMinute, conns: 4, inFlight: inFlight, seed: 7,
		logger: log.New(io.Discard, "", 0), readings: func(context.Context, *pgx.Conn) (neighbourReadings, error) {
			return neighbourReadings{}, errNoStatements
		}})
	if err != nil {
		t.Fatalf("drive: %v", err)
	}
	return f
}

// errNoStatements stands in for pg_stat_statements, which the test server does not load.
var errNoStatements = errTestNoStatements("the test server loads no pg_stat_statements")

type errTestNoStatements string

func (e errTestNoStatements) Error() string { return string(e) }

func drivenDatabase(t *testing.T, f neighbourFile, name string) neighbourDatabaseRun {
	t.Helper()
	for _, d := range f.Databases {
		if d.Name == name {
			return d
		}
	}
	t.Fatalf("neighbour.json holds no %s", name)
	return neighbourDatabaseRun{}
}

func drivenStatement(t *testing.T, d neighbourDatabaseRun, hash string) neighbourStatementRun {
	t.Helper()
	for _, s := range d.Statements {
		if s.Hash == hash {
			return s
		}
	}
	t.Fatalf("%s ran no statement %s: %+v", d.Name, hash, d.Statements)
	return neighbourStatementRun{}
}

// TestTheNeighbourDriveSendsEachMinutesScheduleInItsMeasuredMinute: on seeded databases, each
// statement sends in minute m of the measured hour its calls of minute m, every call returning, so
// each minute's share sent is whole; its parameters are drawn from the columns its text compares
// them with; a statement on a column the schema lacks runs no call and is named with its share; a
// fitted database runs a read made from its largest table; each database's writes run their
// tables' shares of each operation, keeping every key, check and foreign key, a delete taking no
// claim a delivery refers to and the deliveries it inserts referring only to the half of claims
// its deletes do not take; a write on a table the schema lacks is named with its share; the
// warm-up's calls count in no measured minute; and each database stands beside production's sizes.
func TestTheNeighbourDriveSendsEachMinutesScheduleInItsMeasuredMinute(t *testing.T) {
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	profile.Databases[0].Statements[0].Calls[5] = 40
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	f := neighbourTestDrive(t, admin, profile, neighbourTestNoDrop, name("legion_infra"), name("ledger"))

	if f.ScheduleLowestMinuteShare < 1 || f.ScheduleSentShare < 1 || len(f.ScheduleMinutes) != 60 || f.ServerStatements || f.ServerNote == "" {
		t.Errorf("the schedule's lowest minute sent %g and the hour %g over %d minutes (server %t, %q); want every call of 60 minutes and the missing server read said",
			f.ScheduleLowestMinuteShare, f.ScheduleSentShare, len(f.ScheduleMinutes), f.ServerStatements, f.ServerNote)
	}
	if !f.WindowStart.Equal(f.DriveStart.Add(4*neighbourTestMinute)) || !f.WindowEnd.Equal(f.WindowStart.Add(60*neighbourTestMinute)) {
		t.Errorf("the measured hour runs from %s to %s after a drive from %s, want it from the warm-up's end for 60 minutes", f.WindowStart, f.WindowEnd, f.DriveStart)
	}
	if w := f.Warmup; w.EndedBy != warmupEndedByBound || !w.Start.Equal(f.DriveStart) || !w.End.Equal(f.WindowStart) || w.MaxS != (4*neighbourTestMinute).Seconds() {
		t.Errorf("neighbour.json's warmup is %+v, want -warmup's, ended by its bound at the measured hour's start", w)
	}
	infra := drivenDatabase(t, f, name("legion_infra"))
	s1 := drivenStatement(t, infra, "s1")
	for _, m := range []int{0, 5, 59} {
		want := int64(profile.Databases[0].Statements[0].Calls[m])
		if s1.Scheduled[m] != want || s1.Sent[m] != want || s1.Errors[m] != 0 {
			t.Errorf("s1 in minute %d: %d scheduled, %d sent, %d failed (%s); want its %d calls of that minute sent", m, s1.Scheduled[m], s1.Sent[m], s1.Errors[m], s1.FirstError, want)
		}
	}
	var drawn []string
	for _, p := range s1.Params {
		drawn = append(drawn, p.Table+"."+p.Column)
	}
	if strings.Join(drawn, " ") != "claims.project claims.issue" {
		t.Errorf("s1's parameters are drawn from %v, want claims.project and claims.issue", drawn)
	}
	if len(infra.NotRun) != 1 || infra.NotRun[0].Hash != "s2" || !strings.Contains(infra.NotRun[0].Error, "working_repository") || !near(infra.NotRunShare, 0.3) {
		t.Errorf("the statements that do not run are %+v (%g of the time), want s2 alone, on a column the first commit's schema lacks, at its 0.3", infra.NotRun, infra.NotRunShare)
	}
	if infra.ProductionBytes != 4<<20 || infra.RunBytes <= 0 || len(infra.Relations) != 3 || infra.Relations[0].RunBytes == nil || *infra.Relations[0].RunBytes < 2<<20 ||
		infra.Relations[2].RunBytes != nil {
		t.Errorf("legion_infra's sizes are %d measured and %d run, relations %+v; want the measured claims beside the run's, and the retired table with none", infra.ProductionBytes, infra.RunBytes, infra.Relations)
	}
	ledger := drivenDatabase(t, f, name("ledger"))
	for _, hash := range []string{"fitted-read", "INSERT entries"} {
		s := drivenStatement(t, ledger, hash)
		var sent, scheduled int64
		for m := range s.Sent {
			sent += s.Sent[m]
			scheduled += s.Scheduled[m]
		}
		if scheduled == 0 || sent != scheduled {
			t.Errorf("ledger's %s sent %d of %d scheduled (%s)", hash, sent, scheduled, s.FirstError)
		}
	}
	// Claims' checks drop some candidate rows, and a read of rows from a key near a table's end
	// finds fewer than it asks for, so only the deliveries' inserts must write every tuple.
	for _, c := range []struct {
		hash          string
		writesAllAsks bool
	}{{"INSERT claims", false}, {"INSERT pending_task_deliveries", true}, {"UPDATE claims", false}, {"DELETE claims", false}, {"DELETE pending_task_deliveries", false}} {
		s := drivenStatement(t, infra, c.hash)
		var sent, scheduled, errors, asked, written int64
		for m := range s.Sent {
			sent, scheduled, errors = sent+s.Sent[m], scheduled+s.Scheduled[m], errors+s.Errors[m]
			asked, written = asked+s.Tuples[m], written+s.TuplesWritten[m]
		}
		if scheduled == 0 || sent != scheduled || errors != 0 || asked == 0 || written == 0 || written > asked || (c.writesAllAsks && written != asked) {
			t.Errorf("legion_infra's %s sent %d of %d scheduled with %d failed (%s), writing %d of the %d tuples it asked for; want every call, no failure and its tuples written",
				c.hash, sent, scheduled, errors, s.FirstError, written, asked)
		}
		if *s.ProductionTuples != profileWriteShare(t, profile.Databases[0], c.hash) {
			t.Errorf("legion_infra's %s schedules tuples %v, want its share of its operation's", c.hash, s.ProductionTuples)
		}
	}
	if len(infra.Writes) != 3 {
		t.Errorf("legion_infra's write operations are %+v, want INSERT, UPDATE and DELETE", infra.Writes)
	}
	for _, w := range infra.Writes {
		var sent, written, tablesSent, tablesWritten int64
		for _, s := range infra.Statements {
			if op, _, _ := strings.Cut(s.Hash, " "); s.Origin == neighbourOriginWrites && op == w.Operation {
				for m := range s.Sent {
					tablesSent, tablesWritten = tablesSent+s.Sent[m], tablesWritten+s.TuplesWritten[m]
				}
			}
		}
		for m := range w.Sent {
			sent, written = sent+w.Sent[m], written+w.TuplesWritten[m]
		}
		want := profileWriteOp(t, profile.Databases[0], w.Operation)
		if sent == 0 || sent != tablesSent || written != tablesWritten || w.ProductionStatements != want.Statements || w.ProductionTuples != want.Tuples {
			t.Errorf("legion_infra's %s sent %d statements writing %d tuples beside production's %v and %v, want its tables' %d and %d beside its operation's every table's",
				w.Operation, sent, written, w.ProductionStatements, w.ProductionTuples, tablesSent, tablesWritten)
		}
	}
	if len(infra.WritesNotRun) != 1 || infra.WritesNotRun[0].Hash != "INSERT retired" || !near(infra.WritesNotRun[0].Share, 0.1) {
		t.Errorf("the writes not run are %+v, want the inserts into retired, which the schema lacks, at their 0.1", infra.WritesNotRun)
	}
	dsn, err := neighbourDSN(admin, neighbourTestDatabase(name("legion_infra")))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var inserted, otherHalf int64
	if err := conn.QueryRow(context.Background(), `select count(*), count(*) filter (where (hashtext(row(claim_token)::text) & 1) <> 0)
		from pending_task_deliveries where id >= 1000000000`).Scan(&inserted, &otherHalf); err != nil {
		t.Fatal(err)
	}
	if inserted == 0 || otherHalf != 0 {
		t.Errorf("of the %d deliveries the drive inserted, %d refer to a claim of the half its deletes take, want none", inserted, otherHalf)
	}
}

// TestTheNeighbourDriveWritesTupleOnlyMinutesWithOneStatementPerAllocatedTable: an operation's
// tuples in a minute with no measured statement are written whole, one statement on each table
// their shares give tuples, a table of no share none, and a single tuple goes to one table in its
// own minute; production's statement count stays zero.
func TestTheNeighbourDriveWritesTupleOnlyMinutesWithOneStatementPerAllocatedTable(t *testing.T) {
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	tables := []neighbourTableShare{{Table: "write_major", Share: 0.75}, {Table: "write_minor", Share: 0.25}, {Table: "write_idle", Share: 0}}
	profile.Databases[3].Writes = &neighbourWrites{Operations: []neighbourWriteOp{
		{Operation: "INSERT", Tuples: neighbourMinutes{0: 8, 1: 1}, Tables: tables},
		{Operation: "UPDATE", Tuples: neighbourMinutes{7: 8, 8: 1}, Tables: tables},
		{Operation: "DELETE", Tuples: neighbourMinutes{58: 1, 59: 8}, Tables: tables},
	}}
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	dsn, err := neighbourDSN(admin, neighbourTestDatabase(name("ledger")))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `create table write_major (id bigint primary key, value bigint not null) with (autovacuum_enabled = false);
		create table write_minor (like write_major including all) with (autovacuum_enabled = false);
		create table write_idle (like write_major including all) with (autovacuum_enabled = false);
		insert into write_major select g, 0 from generate_series(1, 4000) g;
		insert into write_minor select g, 0 from generate_series(1, 4000) g;
		insert into write_idle select g, 0 from generate_series(1, 4000) g;
		create table changed_rows (relation text not null, operation text not null);
		create function record_changed_row() returns trigger language plpgsql as $$
		begin
			insert into changed_rows values (TG_TABLE_NAME, TG_OP);
			return null;
		end $$;
		create trigger record_change after insert or update or delete on write_major for each row execute function record_changed_row();
		create trigger record_change after insert or update or delete on write_minor for each row execute function record_changed_row();
		create trigger record_change after insert or update or delete on write_idle for each row execute function record_changed_row();`); err != nil {
		t.Fatal(err)
	}
	f, err := driveNeighbours(ctx, neighbourDriveOptions{dsn: admin, profile: profile, profileSHA256: "sha",
		only: []string{name("ledger")}, writesOnly: true, duration: 64 * neighbourTestMinute, minute: neighbourTestMinute,
		conns: 4, inFlight: neighbourTestNoDrop, seed: 7, logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatalf("drive: %v", err)
	}
	d := drivenDatabase(t, f, name("ledger"))
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		Writes []struct {
			Operation           string    `json:"operation"`
			SyntheticStatements [60]int64 `json:"synthetic_statements"`
		} `json:"writes"`
		Statements []struct {
			Hash                string    `json:"hash"`
			SyntheticStatements [60]int64 `json:"synthetic_statements"`
		} `json:"statements"`
	}
	if err := json.Unmarshal(b, &record); err != nil {
		t.Fatal(err)
	}
	if len(d.WritesNotRun) != 0 {
		t.Errorf("tuple-only writes could not run: %+v", d.WritesNotRun)
	}
	for _, target := range []struct {
		op                  string
		minute, smallMinute int
	}{{"INSERT", 0, 1}, {"UPDATE", 7, 8}, {"DELETE", 59, 58}} {
		found := false
		for _, w := range d.Writes {
			if w.Operation != target.op {
				continue
			}
			found = true
			for m := range 60 {
				wantCalls, wantTuples := int64(0), int64(0)
				if m == target.minute {
					wantCalls, wantTuples = 2, 8
				}
				if m == target.smallMinute {
					wantCalls, wantTuples = 1, 1
				}
				if w.ProductionStatements[m] != 0 || w.Sent[m] != wantCalls || w.TuplesWritten[m] != wantTuples {
					t.Errorf("%s minute %d: production %g statements, sent %d, wrote %d tuples; want 0, %d, %d",
						target.op, m, w.ProductionStatements[m], w.Sent[m], w.TuplesWritten[m], wantCalls, wantTuples)
				}
			}
		}
		if !found {
			t.Errorf("the drive reports no %s operation", target.op)
		}
		for _, w := range record.Writes {
			if w.Operation == target.op && (w.SyntheticStatements[target.minute] != 2 || w.SyntheticStatements[target.smallMinute] != 1) {
				t.Errorf("%s plans %d synthetic statements in minute %d and %d in minute %d, want 2 and 1",
					target.op, w.SyntheticStatements[target.minute], target.minute, w.SyntheticStatements[target.smallMinute], target.smallMinute)
			}
		}
		for _, table := range []struct {
			name   string
			tuples int64
		}{{"write_major", 6}, {"write_minor", 2}, {"write_idle", 0}} {
			hash := target.op + " " + table.name
			var changed int64
			if err := conn.QueryRow(ctx, "select count(*) from changed_rows where relation = $1 and operation = $2", table.name, target.op).Scan(&changed); err != nil {
				t.Fatal(err)
			}
			wantChanged := table.tuples
			if table.name == "write_major" {
				wantChanged++
			}
			if changed != wantChanged {
				t.Errorf("%s changed %d real rows, want %d", hash, changed, wantChanged)
			}
			found = false
			for _, s := range d.Statements {
				if s.Hash != hash {
					continue
				}
				found = true
				for m := range 60 {
					wantCalls, wantTuples := int64(0), int64(0)
					if m == target.minute {
						wantTuples = table.tuples
						if wantTuples > 0 {
							wantCalls = 1
						}
					}
					if m == target.smallMinute && table.name == "write_major" {
						wantCalls, wantTuples = 1, 1
					}
					if s.ProductionCalls[m] != 0 || s.Scheduled[m] != wantCalls || s.Sent[m] != wantCalls || s.Errors[m] != 0 ||
						s.Tuples == nil || s.TuplesWritten == nil || s.Tuples[m] != wantTuples || s.TuplesWritten[m] != wantTuples {
						t.Errorf("%s minute %d: measured %g, scheduled %d, sent %d, errors %d (%s), asked %v, wrote %v; want measured 0, calls %d and tuples %d",
							hash, m, s.ProductionCalls[m], s.Scheduled[m], s.Sent[m], s.Errors[m], s.FirstError, s.Tuples, s.TuplesWritten, wantCalls, wantTuples)
					}
				}
			}
			if table.tuples > 0 && !found {
				t.Errorf("%s has tuples but no driven statement", hash)
			}
			for _, s := range record.Statements {
				if s.Hash == hash {
					want := int64(0)
					if table.tuples > 0 {
						want = 1
					}
					if s.SyntheticStatements[target.minute] != want {
						t.Errorf("%s minute %d plans %d synthetic statements, want %d", hash, target.minute, s.SyntheticStatements[target.minute], want)
					}
					wantSmall := int64(0)
					if table.name == "write_major" {
						wantSmall = 1
					}
					if s.SyntheticStatements[target.smallMinute] != wantSmall {
						t.Errorf("%s minute %d plans %d synthetic statements, want %d", hash, target.smallMinute, s.SyntheticStatements[target.smallMinute], wantSmall)
					}
				}
			}
		}
	}
}

// profileWriteShare is the tuples in each minute hash, "OPERATION table", takes of db's writes.
func profileWriteShare(t *testing.T, db neighbourDatabase, hash string) neighbourMinutes {
	t.Helper()
	op, table, _ := strings.Cut(hash, " ")
	for _, o := range db.Writes.Operations {
		for _, s := range o.Tables {
			if o.Operation == op && s.Table == table {
				return o.Tuples.scaled(s.Share)
			}
		}
	}
	t.Fatalf("%s writes no %s", db.Name, hash)
	return neighbourMinutes{}
}

// TestTheNeighbourDriveRunsTheWritesAlone: with writesOnly, the calibration's first run, each
// database runs its writes and none of its reads, and neighbour.json says so.
func TestTheNeighbourDriveRunsTheWritesAlone(t *testing.T) {
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	f := neighbourTestDriveOf(t, admin, profile, neighbourTestNoDrop, true, name("legion_infra"), name("ledger"), name("broker"))
	if !f.WritesOnly || f.ScheduleSentShare < 1 {
		t.Errorf("a run of the writes alone says writes_only %t and sent %g of its schedule, want true and all of it", f.WritesOnly, f.ScheduleSentShare)
	}
	for _, d := range f.Databases {
		for _, s := range d.Statements {
			if s.Origin != neighbourOriginWrites {
				t.Errorf("%s ran %s (%s) in a run of the writes alone", d.Name, s.Hash, s.Origin)
			}
		}
	}
	if n := len(drivenDatabase(t, f, name("legion_infra")).Statements); n != 5 {
		t.Errorf("legion_infra ran %d writes alone, want its 5 that its schema holds", n)
	}
}

// TestTheNeighbourDriveNamesAMinuteItCouldNotSend: a statement that takes longer than its calls'
// spacing on a database whose in-flight bound is one drops the arrivals past it, and the minutes it
// dropped them in fall under the share a run needs.
func TestTheNeighbourDriveNamesAMinuteItCouldNotSend(t *testing.T) {
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	profile.Databases[2].Statements[0].Text = "select r.id, pg_sleep(0.01) from requests r where r.enrollment_id = $1 and r.state = $2"
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	f := neighbourTestDrive(t, admin, profile, 1, name("broker"))
	b1 := drivenStatement(t, drivenDatabase(t, f, name("broker")), "b1")
	var dropped int64
	for _, d := range b1.Dropped {
		dropped += d
	}
	if dropped == 0 || f.ScheduleLowestMinuteShare >= neighbourMinuteSentFloor {
		t.Errorf("a statement of 10 ms at 20 calls a 50 ms minute with one call in flight dropped %d and its lowest minute sent %g, want drops and a minute under %g",
			dropped, f.ScheduleLowestMinuteShare, neighbourMinuteSentFloor)
	}
}

// TestTheNeighbourHourStartsWhereTheWarmUpEnded: a warm-up whose -warmup-end-file is there from the
// start ends at its minimum, not at -warmup, and neighbour.json records it ended by the file. The
// measured hour and the read at each of its minute edges start there, so a drive whose -duration
// holds an hour from the latest warm-up end the test takes, and two minutes more, sends every
// minute whole, which an hour from -warmup would cut.
func TestTheNeighbourHourStartsWhereTheWarmUpEnded(t *testing.T) {
	const minute = neighbourTestMinute
	// latest is how long after the drive's start the warm-up may end, the look that found the file
	// coming late on a busy machine, and still count as ended at its minimum: under -warmup's 40.
	const latest = 14 * minute
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	file := filepath.Join(t.TempDir(), "warm")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var reads []time.Time
	f, err := driveNeighbours(context.Background(), neighbourDriveOptions{dsn: admin, profile: profile, profileSHA256: "sha", only: []string{name("legion_infra")},
		warmup: 40 * minute, warmupMin: 4 * minute, warmupEndFile: file, warmupPoll: minute / 5, duration: latest + 62*minute,
		minute: minute, conns: 4, inFlight: neighbourTestNoDrop, seed: 7, logger: log.New(io.Discard, "", 0),
		readings: func(context.Context, *pgx.Conn) (neighbourReadings, error) {
			mu.Lock()
			defer mu.Unlock()
			reads = append(reads, time.Now())
			return neighbourReadings{}, nil
		}})
	if err != nil {
		t.Fatalf("drive: %v", err)
	}

	w := f.Warmup
	if took := w.End.Sub(w.Start); w.EndedBy != endedByFile || !w.Start.Equal(f.DriveStart) || took < 4*minute || took > latest ||
		w.MinS != (4*minute).Seconds() || w.MaxS != (40*minute).Seconds() {
		t.Fatalf("neighbour.json's warmup is %+v, %s long; want it ended by the file at its minimum, %s", w, took, 4*minute)
	}
	if !f.WindowStart.Equal(w.End) || !f.WindowEnd.Equal(w.End.Add(60*minute)) {
		t.Errorf("the measured hour runs from %s to %s, want it from the warm-up's end at %s for 60 minutes", f.WindowStart, f.WindowEnd, w.End)
	}
	if f.ScheduleLowestMinuteShare < 1 || f.ScheduleSentShare < 1 {
		t.Errorf("the lowest minute sent %g of its schedule and the hour %g, want every minute whole", f.ScheduleLowestMinuteShare, f.ScheduleSentShare)
	}
	if len(reads) != 62 {
		t.Fatalf("pg_stat_statements was read %d times, want once before the schedule and at the hour's 61 minute edges", len(reads))
	}
	for m, at := range reads[1:] {
		if edge := w.End.Add(time.Duration(m) * minute); at.Before(edge) || (m == 0 && at.After(edge.Add(10*minute))) {
			t.Errorf("minute edge %d was read at %s, want it at the warm-up's end plus %d minutes, %s", m, at, m, edge)
		}
	}
}

// TestTheNeighbourDriveRefusesAWarmUpMinimumPastItsBound: a -warmup-min past -warmup is refused
// before the drive reads its inputs; one within it is not.
func TestTheNeighbourDriveRefusesAWarmUpMinimumPastItsBound(t *testing.T) {
	dir := t.TempDir()
	args := func(minimum string) []string {
		return []string{"-dsn-file", filepath.Join(dir, "pg-url"), "-profile", filepath.Join(dir, "profile.json"), "-duration", "2h",
			"-warmup", "30m", "-warmup-min", minimum, "-warmup-end-file", filepath.Join(dir, "warm"), "-out", filepath.Join(dir, "neighbour.json")}
	}
	want := "-warmup-min 40m0s is more than -warmup 30m0s"
	if err := runNeighbourDrive(args("40m")); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("a minimum past the bound: %v, want a refusal naming %q", err, want)
	}
	if err := runNeighbourDrive(args("20m")); err == nil || strings.Contains(err.Error(), "-warmup") {
		t.Errorf("a warm-up of 20 to 30 minutes was refused by its flags: %v", err)
	}
}

func TestTheNeighbourDriveMeasuresTheWindowFromItsStartMinute(t *testing.T) {
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	calls := &profile.Databases[0].Statements[0].Calls
	calls[0], calls[39], calls[40], calls[54], calls[55] = 0, 30, 25, 12, 30
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	f, err := driveNeighbours(context.Background(), neighbourDriveOptions{dsn: admin, profile: profile, profileSHA256: "sha", only: []string{name("legion_infra")},
		warmup: 4 * neighbourTestMinute, duration: 21 * neighbourTestMinute, startMinute: 40, minutes: 15, minute: neighbourTestMinute, conns: 4,
		inFlight: neighbourTestNoDrop, seed: 7, logger: log.New(io.Discard, "", 0), readings: func(context.Context, *pgx.Conn) (neighbourReadings, error) {
			return neighbourReadings{}, errNoStatements
		}})
	if err != nil {
		t.Fatalf("drive: %v", err)
	}
	if f.StartMinute != 40 || f.Minutes != 15 || !f.WindowStart.Equal(f.DriveStart.Add(4*neighbourTestMinute)) || !f.WindowEnd.Equal(f.WindowStart.Add(15*neighbourTestMinute)) {
		t.Errorf("the window is minute %d for %d minutes, from %s to %s after a drive from %s; want minute 40 for 15 minutes from the warm-up's end",
			f.StartMinute, f.Minutes, f.WindowStart, f.WindowEnd, f.DriveStart)
	}
	var rows []int
	for _, m := range f.ScheduleMinutes {
		rows = append(rows, m.Minute)
	}
	if len(rows) != 15 || rows[0] != 40 || rows[14] != 54 || f.ScheduleLowestMinuteShare < 1 || f.ScheduleSentShare < 1 {
		t.Errorf("the schedule's rows are minutes %v, lowest share %g, window's %g; want minutes 40 to 54, each sent whole", rows, f.ScheduleLowestMinuteShare, f.ScheduleSentShare)
	}
	infra := drivenDatabase(t, f, name("legion_infra"))
	s1 := drivenStatement(t, infra, "s1")
	for _, m := range []int{40, 47, 54} {
		if want := int64(calls[m]); s1.Scheduled[m] != want || s1.Sent[m] != want {
			t.Errorf("s1 in minute %d: %d scheduled and %d sent, want its %d calls of that minute", m, s1.Scheduled[m], s1.Sent[m], want)
		}
	}
	for _, s := range infra.Statements {
		var inside int64
		for m := range s.Scheduled {
			if m >= 40 && m < 55 {
				inside += s.Scheduled[m]
				continue
			}
			if s.Scheduled[m] != 0 || s.Sent[m] != 0 || (s.Tuples != nil && s.Tuples[m] != 0) {
				t.Errorf("%s in minute %d, outside the window: %d scheduled, %d sent; want none, and no tuple", s.Hash, m, s.Scheduled[m], s.Sent[m])
			}
		}
		if s.Hash == "INSERT pending_task_deliveries" && (inside == 0 || s.Tuples == nil || s.Tuples[47] == 0) {
			t.Errorf("%s scheduled %d calls in the window and asked for tuples %v, want calls and minute 47's tuples", s.Hash, inside, s.Tuples)
		}
	}
}

func TestTheNeighbourDriveRefusesAWindowOutsideTheHour(t *testing.T) {
	dir := t.TempDir()
	args := func(window ...string) []string {
		return append([]string{"-dsn-file", filepath.Join(dir, "pg-url"), "-profile", filepath.Join(dir, "profile.json"), "-duration", "50m",
			"-warmup", "30m", "-out", filepath.Join(dir, "neighbour.json")}, window...)
	}
	for _, c := range []struct {
		window     []string
		identities []string
	}{
		{[]string{"-start-minute", "60"}, []string{"-start-minute", "60"}},
		{[]string{"-start-minute", "-1"}, []string{"-start-minute", "-1"}},
		{[]string{"-minutes", "-1"}, []string{"-minutes", "-1"}},
		{[]string{"-start-minute", "50", "-minutes", "15"}, []string{"-start-minute", "50", "-minutes", "15"}},
		{[]string{"-start-minute", "45", "-minutes", "15", "-writes-only"}, []string{"-writes-only", "45", "59"}},
	} {
		err := runNeighbourDrive(args(c.window...))
		for _, identity := range c.identities {
			if err == nil || !strings.Contains(err.Error(), identity) {
				t.Errorf("%v: %v, want a refusal identifying %q", c.window, err, identity)
			}
		}
	}
	if err := runNeighbourDrive(args("-start-minute", "45", "-minutes", "15")); err == nil || strings.Contains(err.Error(), "minute") {
		t.Errorf("minutes 45 to 59 were refused by their flags: %v", err)
	}
}

func TestTheNeighbourDriveKeepsBoundaryWindowsAndServerReadingsInHourMinutes(t *testing.T) {
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	for _, c := range []struct {
		start, minutes, last int
	}{
		{0, 2, 1},
		{45, 0, 59},
	} {
		t.Run(fmt.Sprintf("start-%d", c.start), func(t *testing.T) {
			reads := int64(0)
			f, err := driveNeighbours(context.Background(), neighbourDriveOptions{
				dsn: admin, profile: profile, only: []string{name("legion_infra")},
				startMinute: c.start, minutes: c.minutes, warmup: 4 * neighbourTestMinute,
				duration: time.Duration(7+c.last-c.start) * neighbourTestMinute,
				minute:   neighbourTestMinute, conns: 4, inFlight: neighbourTestNoDrop, seed: 7,
				logger: log.New(io.Discard, "", 0),
				readings: func(context.Context, *pgx.Conn) (neighbourReadings, error) {
					reads++
					return neighbourReadings{Rows: []neighbourStatReading{{
						Database: neighbourTestDatabase(name("legion_infra")), QueryID: 1,
						Query: profile.Databases[0].Statements[0].Text, Calls: reads * 3, ExecMs: float64(reads) * 6,
					}}}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if f.StartMinute != c.start || f.Minutes != c.last-c.start+1 || !f.WindowStart.Equal(f.Warmup.End) ||
				!f.WindowEnd.Equal(f.WindowStart.Add(time.Duration(c.last-c.start+1)*neighbourTestMinute)) {
				t.Errorf("window is start %d for %d minutes from %s to %s, warm-up ended %s", f.StartMinute, f.Minutes, f.WindowStart, f.WindowEnd, f.Warmup.End)
			}
			if !f.ServerStatements || reads != int64(c.last-c.start+3) {
				t.Fatalf("server readings: %d, available %t (%s); want the probe and each window edge", reads, f.ServerStatements, f.ServerNote)
			}
			s := drivenStatement(t, drivenDatabase(t, f, name("legion_infra")), "s1")
			for m := range 60 {
				if m < c.start || m > c.last {
					if s.Scheduled[m] != 0 || s.Sent[m] != 0 || s.ServerCalls[m] != 0 {
						t.Errorf("minute %d outside the window: scheduled %d, sent %d, server %g", m, s.Scheduled[m], s.Sent[m], s.ServerCalls[m])
					}
					continue
				}
				if s.Scheduled[m] == 0 || s.Sent[m] != s.Scheduled[m] || s.ServerCalls[m] != 3 || s.ServerMeanMs[m] != 2 {
					t.Errorf("minute %d: scheduled %d, sent %d, server %g calls at %g ms", m, s.Scheduled[m], s.Sent[m], s.ServerCalls[m], s.ServerMeanMs[m])
				}
			}
		})
	}
}

func TestTheNeighbourDriveDispatchesProfileMinutesAtTheirWindowOffsets(t *testing.T) {
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	profile.Databases[0].Writes = nil
	profile.Databases[0].Statements = []neighbourStatement{
		{Hash: "first", Text: "insert into observed (profile_minute, at) values (45, clock_timestamp())", Calls: neighbourMinutes{45: 1}},
		{Hash: "last", Text: "insert into observed (profile_minute, at) values (59, clock_timestamp())", Calls: neighbourMinutes{59: 1}},
	}
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	dsn, err := neighbourDSN(admin, neighbourTestDatabase(name("legion_infra")))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), "create table observed (profile_minute integer, at timestamptz)"); err != nil {
		t.Fatal(err)
	}
	f, err := driveNeighbours(context.Background(), neighbourDriveOptions{dsn: admin, profile: profile,
		startMinute: 45, minutes: 15, only: []string{name("legion_infra")}, duration: 17 * neighbourTestMinute, minute: neighbourTestMinute,
		conns: 2, inFlight: neighbourTestNoDrop, seed: 7, logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(context.Background(), "select profile_minute, at from observed order by profile_minute")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var minute int
	var at time.Time
	observed := map[int]time.Time{}
	_, err = pgx.ForEachRow(rows, []any{&minute, &at}, func() error {
		if _, exists := observed[minute]; exists {
			t.Errorf("profile minute %d was dispatched more than once", minute)
		}
		observed[minute] = at
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(observed) != 2 {
		t.Fatalf("observed %v, want one call each for profile minutes 45 and 59", observed)
	}
	lastSlot := f.WindowStart.Add(14 * neighbourTestMinute)
	if observed[45].Before(f.WindowStart) || !observed[45].Before(lastSlot) || observed[59].Before(lastSlot) {
		t.Errorf("observed %v in window %s to %s; want profile minute 45 before window minute 14, and minute 59 at or after it", observed, f.WindowStart, f.WindowEnd)
	}
}

func TestTheNeighbourDriveRefusesInvalidDirectWindowsBeforeConnecting(t *testing.T) {
	for _, c := range []struct{ start, minutes int }{{-1, 0}, {60, 0}, {0, -1}, {45, 16}} {
		_, err := driveNeighbours(context.Background(), neighbourDriveOptions{startMinute: c.start, minutes: c.minutes})
		if err == nil || !strings.Contains(err.Error(), "minute") {
			t.Errorf("start %d for %d minutes: %v, want a window refusal before connecting", c.start, c.minutes, err)
		}
	}
}
