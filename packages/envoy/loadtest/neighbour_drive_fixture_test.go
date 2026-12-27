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

const neighbourTestMinute = 50 * time.Millisecond

const neighbourTestNoDrop = 1 << 20

func neighbourTestDrive(t *testing.T, admin string, profile neighbourProfile, inFlight int64, only ...string) neighbourFile {
	t.Helper()
	return neighbourTestDriveOf(t, admin, profile, inFlight, false, only...)
}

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
