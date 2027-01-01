package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func fixedCalculationTestDSN(t *testing.T, option string) string {
	t.Helper()
	dsn := storetest.Open(t).Pool.Config().ConnString()
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + option
}

func fixedCalculationTestFile(t *testing.T, dsn string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte(dsn), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestFixedCalculationPrintsEveryTime(t *testing.T) {
	t.Parallel()
	for name, where := range map[string][]string{
		"on the database": {"-dsn-file", fixedCalculationTestFile(t, fixedCalculationTestDSN(t, "application_name=fixed"))},
		"on this machine": {"-here"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			if err := fixedCalculationCommand(append(where, "-times", "2"), &out); err != nil {
				t.Fatal(err)
			}
			var got serverSpeed
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Seconds) != 2 || len(got.At) != 2 || got.Seconds[0] < 0.05 || got.Seconds[1] < 0.05 || got.At[1].Sub(got.At[0]).Seconds() < got.Seconds[0] {
				t.Errorf("fixed-calculation printed %s, want the start and the seconds of two runs, one after the other", out.String())
			}
		})
	}
}

func TestFixedCalculationTurnsTheParallelWorkersOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := fixedCalculationTestDSN(t, "debug_parallel_query=on")
	plan := func(conn *pgx.Conn) string {
		t.Helper()
		rows, err := conn.Query(ctx, "explain "+fixedCalculationSQL)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(lines, "\n")
	}
	open, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Close(ctx) }()
	if got := plan(open); !strings.Contains(got, "Workers Planned") {
		t.Fatalf("a session that forces parallel workers plans none, so this test shows nothing:\n%s", got)
	}
	session, err := fixedCalculationSession(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close(ctx) }()
	if got := plan(session); strings.Contains(got, "Workers Planned") {
		t.Errorf("the calculation's session plans a parallel worker:\n%s", got)
	}
}

func TestFixedCalculationKeepsTheTimesBeforeAFailure(t *testing.T) {
	t.Parallel()
	runs := 0
	got, err := timeFixedCalculation(3, 7, func() (int64, error) {
		if runs++; runs == 3 {
			return 0, errors.New("the connection is gone")
		}
		return 7, nil
	})
	if err == nil || !strings.Contains(err.Error(), "the connection is gone") || len(got.Seconds) != 2 || len(got.At) != 2 {
		t.Errorf("a third run that fails gives %+v and the error %v, want the two times before it and its reason", got, err)
	}
	if got, err := timeFixedCalculation(3, 7, func() (int64, error) { return 8, nil }); err == nil || len(got.Seconds) != 0 {
		t.Errorf("a wrong result gives %+v and the error %v, want no time and an error", got, err)
	}
	var out bytes.Buffer
	err = fixedCalculationCommand([]string{"-dsn-file", fixedCalculationTestFile(t, fixedCalculationTestDSN(t, "statement_timeout=100ms"))}, &out)
	if err == nil || !strings.Contains(err.Error(), "statement timeout") || !json.Valid(out.Bytes()) {
		t.Errorf("a database that ends the calculation gives the error %v and prints %q, want its reason and JSON with no time", err, out.String())
	}
}

func TestFixedCalculationRefusesAnUnclearPlace(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{}, {"-here", "-dsn-file", "dsn"}, {"-here", "-times", "0"}, {"-here", "more"}} {
		var out bytes.Buffer
		if err := fixedCalculationCommand(args, &out); err == nil || out.Len() > 0 {
			t.Errorf("fixed-calculation %q gives the error %v and prints %q, want a refusal alone", args, err, out.String())
		}
	}
}
