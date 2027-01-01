package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const fixedCalculationFile = "fixed-calculation.json"

const (
	fixedCalculationSQL     = `select sum(hashint8(i)) from generate_series(1, 20000000) i`
	fixedCalculationSum     = -3418882511806
	fixedCalculationNumbers = 5_000_000
	fixedCalculationMedian  = 9221438565641711693
)

func runFixedCalculation(args []string) error { return fixedCalculationCommand(args, os.Stdout) }

func fixedCalculationCommand(args []string, out io.Writer) error {
	fs := newCommandFlagSet("fixed-calculation", "-dsn-file <file> | -here [-times <n>]",
		"Times one fixed calculation, one run after another, and prints when each run began and its seconds as JSON.\n"+
			"Run it while no load runs, to tell a slow machine from a slow shape. Where a run fails, it prints the times\n"+
			"before it and ends with the reason.")
	dsnFile := fs.String("dsn-file", "", "file holding the instance's login as a Postgres DSN: the instance runs "+fixedCalculationSQL+" on one connection, with no parallel worker and no compiler")
	here := fs.Bool("here", false, fmt.Sprintf("this machine sorts the same %d numbers on one thread, as a Dispatch server's own machine does in its container", fixedCalculationNumbers))
	times := fs.Int("times", 3, "how many times it runs, one after another")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case (*dsnFile == "") == !*here:
		return errors.New("give either -dsn-file, for the database, or -here, for this machine")
	case *times < 1:
		return fmt.Errorf("-times must be 1 or more, not %d", *times)
	}
	var speed serverSpeed
	var err error
	if *here {
		speed, err = timeMachineCalculation(*times)
	} else {
		speed, err = timeDatabaseCalculation(*dsnFile, *times)
	}
	return errors.Join(err, json.NewEncoder(out).Encode(speed))
}

func timeFixedCalculation(times int, want int64, calculate func() (int64, error)) (speed serverSpeed, err error) {
	for range times {
		started := time.Now()
		got, err := calculate()
		took := time.Since(started)
		if err != nil {
			return speed, fmt.Errorf("run the calculation: %w", err)
		}
		if got != want {
			return speed, fmt.Errorf("the calculation gave %d, not %d", got, want)
		}
		speed.At, speed.Seconds = append(speed.At, started.UTC()), append(speed.Seconds, took.Seconds())
	}
	return speed, nil
}

func fixedCalculationSession(ctx context.Context, dsn string) (*pgx.Conn, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect to the instance: %w", err)
	}
	if _, err := conn.Exec(ctx, "set max_parallel_workers_per_gather = 0; set jit = off"); err != nil {
		return nil, errors.Join(fmt.Errorf("turn the parallel workers and the compiler off: %w", err), conn.Close(context.WithoutCancel(ctx)))
	}
	return conn, nil
}

func timeDatabaseCalculation(dsnFile string, times int) (serverSpeed, error) {
	dsn, err := readNeighbourDSN(dsnFile)
	if err != nil {
		return serverSpeed{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	conn, err := fixedCalculationSession(ctx, dsn)
	if err != nil {
		return serverSpeed{}, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	return timeFixedCalculation(times, fixedCalculationSum, func() (sum int64, err error) {
		err = conn.QueryRow(ctx, fixedCalculationSQL).Scan(&sum)
		return sum, err
	})
}

func timeMachineCalculation(times int) (serverSpeed, error) {
	numbers := make([]uint64, fixedCalculationNumbers)
	return timeFixedCalculation(times, fixedCalculationMedian, func() (int64, error) {
		fixed := rand.NewPCG(1, 2)
		for i := range numbers {
			numbers[i] = fixed.Uint64()
		}
		slices.Sort(numbers)
		return int64(numbers[len(numbers)/2]), nil
	})
}

type fixedCalculationReading struct {
	When  string `json:"when"`
	Where string `json:"where"`
	Node  string `json:"node,omitempty"`
	serverSpeed
	Error string `json:"error,omitempty"`
}

func (r fixedCalculationReading) times() string {
	times := make([]string, 0, len(r.Seconds))
	for _, s := range r.Seconds {
		times = append(times, fmt.Sprintf("%.3f", s))
	}
	return strings.Join(times, ", ")
}

type reportFixedCalculation struct {
	Readings []fixedCalculationReading `json:"readings"`
	Unread   string                    `json:"unread,omitempty"`
}

func readStepFixedCalculation(path string) *reportFixedCalculation {
	readings, found, err := readStepFile[[]fixedCalculationReading](path, "fixed calculation", "a list of fixed calculations", true)
	switch {
	case err != nil:
		return &reportFixedCalculation{Unread: err.Error()}
	case !found:
		return &reportFixedCalculation{Unread: "the run's files hold no " + filepath.Base(path)}
	}
	return &reportFixedCalculation{Readings: readings}
}

func renderFixedCalculationMarkdown(b *strings.Builder, f *reportFixedCalculation) {
	fmt.Fprint(b, "\n## The fixed calculation\n\n")
	switch {
	case f == nil:
		fmt.Fprintln(b, "Not read: the judge's input holds no record of it.")
		return
	case f.Unread != "":
		fmt.Fprintf(b, "Not read: %s.\n", f.Unread)
		return
	}
	cell := func(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "|", "\\|"), "\n", " ") }
	fmt.Fprintf(b, "The seconds of one calculation that is the same in every run, with no load, before the load and after it: on the database `%s`, "+
		"and on each Dispatch server the sort of %d fixed numbers on one thread. A slower time than another run's is a slower machine. Nothing here is gated.\n\n",
		fixedCalculationSQL, fixedCalculationNumbers)
	fmt.Fprintln(b, "| when | where | node | seconds | failure |\n| --- | --- | --- | --- | --- |")
	for _, r := range f.Readings {
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s |\n", r.When, r.Where, r.Node, r.times(), cell(r.Error))
	}
}

func fixedCalculationText(dir string) []string {
	later, _ := filepath.Glob(filepath.Join(dir, shapeStepFile(fixedCalculationFile, "*")))
	var lines []string
	for _, path := range append([]string{filepath.Join(dir, fixedCalculationFile)}, later...) {
		file := filepath.Base(path)
		f := readStepFixedCalculation(path)
		if f.Unread != "" {
			lines = append(lines, "fixed calculation lost: "+f.Unread)
			continue
		}
		readings := make([]string, 0, len(f.Readings))
		for _, r := range f.Readings {
			text := r.When + " the load, " + r.Where
			if r.Node != "" {
				text += " on " + r.Node
			}
			if len(r.Seconds) > 0 {
				text += " took " + r.times() + " s"
			}
			if r.Error != "" {
				text += " failed: " + r.Error
			}
			readings = append(readings, text)
		}
		lines = append(lines, "fixed calculation ("+file+"): "+strings.Join(readings, "; "))
	}
	return lines
}
