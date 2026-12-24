package main

import (
	"context"
	"io"
	"log"
	"strings"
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
