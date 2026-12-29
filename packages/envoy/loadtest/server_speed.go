package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

// serverSpeedSQL is arithmetic over rows that the server makes itself, about a second of one core: it
// reads no table, so its time tells one processor from another and an idle one from a busy one.
const serverSpeedSQL = `select count(*) from generate_series(1, 3000) a, generate_series(1, 4000) b where (a * b) % 7 = 3`

// serverSpeedRows is the pairs whose product leaves 3 over 7.
const serverSpeedRows = 1469898

const serverSpeedFile = "server-speed.json"

type serverSpeed struct {
	At      []time.Time `json:"at"`
	Seconds []float64   `json:"seconds"`
}

func runServerSpeed(args []string) error { return serverSpeedCommand(args, os.Stdout) }

func serverSpeedCommand(args []string, out io.Writer) error {
	fs := newCommandFlagSet("server-speed", "-dsn-file <file> [-times <n>]",
		"Times one fixed computation on the server, over no table and on one connection, and prints each time in\n"+
			"seconds as JSON. Run it on an idle instance to compare two instances' processors, and under a load to\n"+
			"see what the load costs one connection.")
	dsnFile := fs.String("dsn-file", "", "file holding the run instance's login as a Postgres DSN (required)")
	times := fs.Int("times", 3, "how many times it runs, one after another")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *dsnFile == "":
		return errors.New("-dsn-file is required: the file that holds the instance's login")
	case *times < 1:
		return fmt.Errorf("-times must be 1 or more, not %d", *times)
	}
	dsn, err := readNeighbourDSN(*dsnFile)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	speed, err := timeServer(ctx, dsn, *times)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(speed)
}

func timeServer(ctx context.Context, dsn string, times int) (speed serverSpeed, err error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return speed, fmt.Errorf("connect to the instance: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err := conn.Exec(ctx, "set jit = off"); err != nil {
		return speed, fmt.Errorf("turn the compiler off for the computation: %w", err)
	}
	for range times {
		var rows int64
		started := time.Now()
		if err := conn.QueryRow(ctx, serverSpeedSQL).Scan(&rows); err != nil {
			return speed, fmt.Errorf("run the computation: %w", err)
		}
		if rows != serverSpeedRows {
			return speed, fmt.Errorf("the computation counted %d, not %d", rows, serverSpeedRows)
		}
		speed.At, speed.Seconds = append(speed.At, started.UTC()), append(speed.Seconds, time.Since(started).Seconds())
	}
	return speed, nil
}
