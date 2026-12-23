package main

import (
	"context"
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
