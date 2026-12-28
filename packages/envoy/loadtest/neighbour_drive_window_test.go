package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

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

// TestTheNeighbourDriveReadsWhatTheLoadDoesToTheServer: a session that waits for its client counts in
// each minute's mean, and the fixed computation is timed before the load and in the minutes named.
func TestTheNeighbourDriveReadsWhatTheLoadDoesToTheServer(t *testing.T) {
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	stalled, err := pgx.Connect(t.Context(), admin)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := stalled.Query(t.Context(), "select repeat('x', 1000000) from generate_series(1, 200)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stalled.PgConn().Conn().Close()
		rows.Close()
	})
	f, err := driveNeighbours(t.Context(), neighbourDriveOptions{
		dsn: admin, profile: profile, only: []string{name("legion_infra")}, startMinute: 44, minutes: 3, warmup: neighbourTestMinute,
		duration: 6 * neighbourTestMinute, minute: neighbourTestMinute, conns: 4, inFlight: neighbourTestNoDrop, seed: 7,
		logger: log.New(io.Discard, "", 0), speedMinutes: []int{45, 49},
	})
	if err != nil {
		t.Fatal(err)
	}
	for m, n := range f.SendingSessions {
		if inside := m >= 44 && m < 47; inside && (n == nil || *n < 1) || !inside && n != nil {
			t.Errorf("minute %d has %v sessions that wait for their client, want the stalled one in minutes 44 to 46 alone (%s)", m, n, f.LoadNote)
		}
	}
	var minutes []int
	for _, s := range f.ServerSpeed {
		if s.Seconds <= 0 {
			t.Errorf("the computation took %g s", s.Seconds)
		}
		if s.Minute != nil {
			minutes = append(minutes, *s.Minute)
		}
	}
	if len(f.ServerSpeed) != neighbourIdleSpeeds+1 || !slices.Equal(minutes, []int{45}) {
		t.Errorf("the computation ran %d times, in minutes %v; want %d before the load and one in minute 45", len(f.ServerSpeed), minutes, neighbourIdleSpeeds)
	}
	md := &markdown{}
	renderNeighbourLoad(md, f)
	if post := md.String(); !strings.Contains(post, "| minute 45 |") || !strings.Contains(post, "| before the load |") {
		t.Errorf("the post does not hold the computation's times:\n%s", post)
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

func TestTheNeighbourDriveRefusesALoadWithNoDatabase(t *testing.T) {
	name := neighbourTestNames(t)
	profile := neighbourTestProfile(name)
	_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
	absent := profile.Databases[0]
	absent.Name = name("absent")
	profile.Databases = append(profile.Databases, absent)
	_, err := driveNeighbours(t.Context(), neighbourDriveOptions{
		dsn: admin, profile: profile, startMinute: 44, minutes: 1, warmup: neighbourTestMinute, minute: neighbourTestMinute,
		duration: 3 * neighbourTestMinute, conns: 2, inFlight: neighbourTestNoDrop, seed: 7, logger: log.New(io.Discard, "", 0),
	})
	if err == nil || !strings.Contains(err.Error(), neighbourTestDatabase(absent.Name)) {
		t.Errorf("a load whose test database the seed did not make gives %v, want a refusal naming it", err)
	}
}
