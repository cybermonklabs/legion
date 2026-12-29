package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	roundTripBeforeFile = "round-trip-before.json"
	roundTripAfterFile  = "round-trip-after.json"
	roundTripSQL        = "SELECT 1"
	roundTripLimitMS    = 1.0
)

type roundTrip struct {
	At       time.Time `json:"at"`
	Route    string    `json:"route"`
	Times    int       `json:"times"`
	MedianMS float64   `json:"median_ms"`
	P95MS    float64   `json:"p95_ms"`
}

func runServerRoundTrip(args []string) error { return serverRoundTripCommand(args, os.Stdout) }

func serverRoundTripCommand(args []string, out io.Writer) error {
	fs := newCommandFlagSet("server-round-trip", "-dsn-file <file> -route direct|proxy [-times <n>]",
		"Times "+roundTripSQL+" on one open connection, one call after another, and prints the median, the p95 and the\n"+
			"number of the calls as JSON ("+roundTripBeforeFile+", "+roundTripAfterFile+"). The opening of the connection is in\n"+
			"none of them. Run it from a machine that sends no load, by the way that Dispatch's servers connect: each\n"+
			"statement of theirs waits for one such round trip.")
	dsnFile := fs.String("dsn-file", "", "file holding the run instance's login, at the address that the calls go to, as a Postgres DSN (required)")
	route := fs.String("route", "", "how that address reaches the instance, which the JSON names: "+linkDirect+", or "+linkProxy+" for the Cloud SQL Auth Proxy (required)")
	times := fs.Int("times", 1000, "how many calls it times")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *dsnFile == "":
		return errors.New("-dsn-file is required: the file that holds the instance's login")
	case *route != linkDirect && *route != linkProxy:
		return fmt.Errorf("-route must be %s or %s, not %q", linkDirect, linkProxy, *route)
	case *times < 1:
		return fmt.Errorf("-times must be 1 or more, not %d", *times)
	}
	dsn, err := readNeighbourDSN(*dsnFile)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	trip, err := timeRoundTrips(ctx, dsn, *times)
	if err != nil {
		return err
	}
	trip.Route = *route
	return json.NewEncoder(out).Encode(trip)
}

func timeRoundTrips(ctx context.Context, dsn string, times int) (roundTrip, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return roundTrip{}, fmt.Errorf("connect to the instance: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	at, took := time.Now(), make([]float64, times)
	for i := range took {
		started := time.Now()
		// The simple protocol sends the statement in one message, where a prepared one's first call takes a second trip.
		if err := conn.PgConn().Exec(ctx, roundTripSQL).Close(); err != nil {
			return roundTrip{}, fmt.Errorf("call %d of %s: %w", i+1, roundTripSQL, err)
		}
		took[i] = float64(time.Since(started)) / float64(time.Millisecond)
	}
	slices.Sort(took)
	return roundTrip{At: at.UTC(), Times: times, MedianMS: nearestRank(took, 0.5), P95MS: nearestRank(took, 0.95)}, nil
}

// A median above roundTripLimitMS moves no verdict: a run's response times hold it once for each statement of a
// request, so how much of them it makes up is for a person to see.
func roundTripText(dir string) []string {
	var lines []string
	for _, reading := range []struct{ file, when string }{{roundTripBeforeFile, "before the run's load"}, {roundTripAfterFile, "on the idle instance after the run"}} {
		lines = append(lines, "round trip "+reading.when+roundTripReadingText(dir, reading.file))
	}
	return lines
}

func roundTripReadingText(dir, file string) string {
	trip, found, err := readStepFile[roundTrip](filepath.Join(dir, file), "round trip", "a "+file, true)
	switch {
	case err != nil:
		return " lost: " + err.Error()
	case !found:
		return " lost: the run shipped no " + file
	case trip.Times == 0:
		return " lost: the run's " + file + " holds no call"
	}
	way := "on the instance's own address"
	if trip.Route == linkProxy {
		way = "through the Auth Proxy"
	}
	s := fmt.Sprintf(": %d calls of %s on one open connection %s took %.3f ms at the median and %.3f ms at p95", trip.Times, roundTripSQL, way, trip.MedianMS, trip.P95MS)
	if trip.MedianMS > roundTripLimitMS {
		s += fmt.Sprintf("; a median above %g ms must be looked at before the run's response times count", roundTripLimitMS)
	}
	return s
}
