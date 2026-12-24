package deployread

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// The exit codes of Run. The deploy step reverts the apply on every code but exitKeep, since a
// read that failed decides nothing.
const (
	exitKeep   = 0
	exitFailed = 1
	exitUsage  = 2
	exitRevert = 3
)

// Connect is the live mode's connection: fan-out's storage connection, dialled as fan-out's own
// user from the service's settings table, with the partition count the table names.
type Connect func(ctx context.Context) (*nats.Conn, uint32, error)

// Run is `envoy-fanout deploy-read` on args. With --applied-at <RFC 3339 time>, it reads the
// running stack through connect's connection (Read), which it closes after; with --records <dir>,
// the recorded window in dir. It prints the verdict with every reason that held to stdout as one
// JSON document, and answers exitKeep or exitRevert; a read or a decode that fails is written to
// stderr and answers exitFailed, and arguments it refuses answer exitUsage.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer, connect Connect) int {
	flags := flag.NewFlagSet("deploy-read", flag.ContinueOnError)
	flags.SetOutput(stderr)
	appliedAt := flags.String("applied-at", "", "the apply's time, in RFC 3339: read the running stack in the 15 minutes after it")
	records := flags.String("records", "", "the directory of a recorded window, read in place of the running stack")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if flags.NArg() > 0 || (*appliedAt == "") == (*records == "") {
		fmt.Fprintln(stderr, "deploy-read takes one of --applied-at <RFC 3339 time> and --records <dir>")
		return exitUsage
	}
	var read Records
	var err error
	if *records != "" {
		read, err = ReadRecords(*records)
	} else {
		at, parseErr := time.Parse(time.RFC3339, *appliedAt)
		if parseErr != nil {
			fmt.Fprintf(stderr, "deploy-read: --applied-at %q is no RFC 3339 time: %v\n", *appliedAt, parseErr)
			return exitUsage
		}
		read, err = readStack(ctx, connect, at, stderr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "deploy-read: %v\n", err)
		return exitFailed
	}
	window, err := read.Window()
	if err != nil {
		fmt.Fprintf(stderr, "deploy-read: %v\n", err)
		return exitFailed
	}
	verdict := Decide(window)
	if err := json.NewEncoder(stdout).Encode(verdict); err != nil {
		fmt.Fprintf(stderr, "deploy-read: print the verdict: %v\n", err)
		return exitFailed
	}
	if verdict.Outcome == Revert {
		return exitRevert
	}
	return exitKeep
}

func readStack(ctx context.Context, connect Connect, appliedAt time.Time, stderr io.Writer) (Records, error) {
	conn, partitions, err := connect(ctx)
	if err != nil {
		return Records{}, err
	}
	defer conn.Close()
	return Read(ctx, Stack{Client: &bus.Client{Conn: conn}, Partitions: partitions, Log: slog.New(slog.NewJSONHandler(stderr, nil))}, appliedAt)
}
