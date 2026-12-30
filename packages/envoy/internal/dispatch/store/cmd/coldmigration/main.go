// Command coldmigration measures one cold migration of Dispatch's whole migration set: it makes an
// empty database on the Postgres server --database-url names (testdb.CreateScratch: a copy of
// template1's files with JIT off, as each template the store's tests migrate is made), opens a
// store on it, runs Store.Migrate, counts the shared-buffer blocks the database's backends hit or
// read (pg_stat_database's blks_hit and blks_read), prints that count against the bound of the
// calibration in force (package calibration), and drops the database. A calibration of another
// baseline than the set's newest gives no bound.
//
// Why it is measured, and how: the store's tests build their templates from one cold migration
// (storetest's Open, and the store package's own templates), so each of their runs pays the
// migration before the tests that need the schema start. The package's test coldmigration_test
// calls the command's run against a PostgreSQL server of its own. It counts work, not time: wall
// time and CPU time both stretch on a loaded machine (CPU time grew from 18 s to 46 s beside 32
// busy loops on 16 CPUs), where the block count of the same migrations moves by under 3%. So the
// test runs beside other tests, and its result is reused until the migrations or the store change.
//
// It prints two lines on stdout: the count of migrations the migration applies
// (store.MigrationCount: the set's baseline as one and each file it does not cover), the blocks,
// the count at which a new baseline is due and the bound, then "cold migration: ok" or "cold migration: OVER THE BOUND: <blocks> blocks is
// above <bound>" with the command that makes a new baseline. It exits 0 at or under the bound and 1
// above it. It exits 2 when it cannot take the measurement (a flag missing or wrong, no calibration
// of the newest baseline, a server it cannot reach, a migration refused or failed) or cannot drop
// the database it made, with a line on stderr that names the cause. No line names the URL, which
// carries the server's password.
//
// With --calibrate it takes a calibration and writes its record to the file the flag names: the
// time and the blocks of a cold migration of the set as built, and of a replay of the whole set
// without its baselines, on two empty databases. The workflow calibration.workflow.yaml beside this
// file runs it on CI runners, race-built as the store's tests are, and gives the commit, the job and
// the runner class that the record names. It exits 0 measured and 2 unmeasured. Only a
// calibration prints a time: coldmigration_test's result is reused from a cache, and a time in a
// reused log describes no run.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	exitWithin     = 0
	exitOver       = 1
	exitUnmeasured = 2
)

// urlFlag is the flag that names the server, as a refusal of its value names it.
const urlFlag = "--database-url"

// detachWait is how long blocksOf waits for the migration's backends to leave the database: each
// adds its counts to pg_stat_database as it exits.
const detachWait = 10 * time.Second

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) (code int) {
	flags := flag.NewFlagSet("coldmigration", flag.ContinueOnError)
	flags.SetOutput(stderr)
	serverURL := flags.String("database-url", "", "the URL of the Postgres server to make the empty database on (required)")
	record := flags.String("calibrate", "", "the file to write a calibration's record to: measure the figures a bound is set from, on two empty databases, in place of a migration against the bound in force")
	commit := flags.String("commit", "", "the commit that this binary was built from, which the record names (required with --calibrate)")
	job := flags.String("job", "", "the URL of the CI job that runs the calibration, which the record names (required with --calibrate)")
	runner := flags.String("runner", "", "the class of the CI runner that the job runs on, which the record names (required with --calibrate)")
	if err := flags.Parse(args); err != nil {
		return exitUnmeasured
	}
	switch {
	case flags.NArg() > 0:
		// The arguments are not printed: a URL given without its flag would be one of them.
		_, _ = fmt.Fprintf(stderr, "cold migration: it takes no argument but its flags, and was given %d\n", flags.NArg())
		return exitUnmeasured
	case *serverURL == "":
		_, _ = fmt.Fprintf(stderr, "cold migration: %s is required: the URL of the Postgres server to make the empty database on\n", urlFlag)
		return exitUnmeasured
	case *record != "" && (*commit == "" || *job == "" || *runner == ""):
		_, _ = fmt.Fprintln(stderr, "cold migration: --calibrate needs --commit, --job and --runner, which its record names")
		return exitUnmeasured
	case *record == "" && (*commit != "" || *job != "" || *runner != ""):
		_, _ = fmt.Fprintln(stderr, "cold migration: --commit, --job and --runner go with --calibrate, the file to write the calibration's record to")
		return exitUnmeasured
	}
	if _, err := testdb.ServerOf(urlFlag, *serverURL); err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	if *record != "" {
		return calibrate(context.Background(), *serverURL, *record, *commit, *job, *runner, stdout, stderr)
	}
	set, err := store.EmbeddedMigrations()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: migrations refused: %v\n", err)
		return exitUnmeasured
	}
	inForce, err := calibration.InForce()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	if err := calibrated(inForce, set); err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	migrations, err := store.MigrationCount()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	ctx := context.Background()
	scratch, err := testdb.CreateScratch(ctx, *serverURL, "template1", "cold_migration")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	defer func() {
		if err := scratch.Drop(ctx, *serverURL); err != nil {
			_, _ = fmt.Fprintf(stderr, "cold migration: %v\n", err)
			code = exitUnmeasured
		}
	}()
	if _, err := migrate(ctx, scratch.URL(), func(s *store.Store) error { return s.Migrate(ctx) }); err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	blocks, err := blocksOf(ctx, *serverURL, scratch.Name)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	within, lines := verdict(migrations, blocks, inForce.Figure(12), inForce.Bound())
	for _, line := range lines {
		_, _ = fmt.Fprintln(stdout, line)
	}
	if !within {
		return exitOver
	}
	return exitWithin
}

func calibrated(record calibration.Record, set []pgmigrate.Migration) error {
	newest, ok := pgmigrate.NewestBaseline(set)
	switch {
	case !ok:
		return errors.New("the set holds no baseline")
	case newest.Name != record.Baseline:
		return fmt.Errorf("the set's newest baseline %s has no calibration of its own: %s measured %s; from the root of a checkout, run `%s`, and do what it prints", newest.Name, calibration.Path, record.Baseline, calibration.CutCommand)
	}
	return nil
}

// verdict is the two lines the command prints for a cold migration of migrations files that hit
// or read blocks blocks, against due, the count at which the next cut is due, and bound, and whether
// it passes: a migration of exactly the bound passes.
func verdict(migrations int, blocks, due, bound int64) (bool, [2]string) {
	measured := fmt.Sprintf("cold migration: %d migrations of Dispatch's set hit or read %d blocks on an empty database; a new baseline is due at %d, the 12 s figure, and the bound is %d",
		migrations, blocks, due, bound)
	if blocks <= bound {
		return true, [2]string{measured, "cold migration: ok"}
	}
	return false, [2]string{measured, fmt.Sprintf("cold migration: OVER THE BOUND: %d blocks is above %d. A new baseline lowers the count: from the root of a checkout, run `%s`, and do what it prints", blocks, bound, calibration.CutCommand)}
}

func migrate(ctx context.Context, databaseURL string, apply func(*store.Store) error) (time.Duration, error) {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return 0, fmt.Errorf("open a store on the database: %w", err)
	}
	defer database.Pool.Close()
	start := time.Now()
	err = apply(database)
	took := time.Since(start)
	if err != nil {
		return 0, fmt.Errorf("migrate the database: %w", err)
	}
	return took, nil
}

func blocksOf(ctx context.Context, serverURL, name string) (int64, error) {
	conn, err := testdb.Connect(ctx, urlFlag, serverURL)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var tracking string
	if err := conn.QueryRow(ctx, `select current_setting('track_counts')`).Scan(&tracking); err != nil {
		return 0, fmt.Errorf("read whether the server counts blocks (track_counts): %w", err)
	}
	if tracking != "on" {
		return 0, fmt.Errorf("the server keeps no block counts (track_counts is %q)", tracking)
	}
	for deadline := time.Now().Add(detachWait); ; {
		var attached int
		if err := conn.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = $1`, name).Scan(&attached); err != nil {
			return 0, fmt.Errorf("read the backends on the database %s: %w", name, err)
		}
		if attached == 0 {
			break
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("%d backends are still on the database %s %s after the store closed its pool", attached, name, detachWait)
		}
		time.Sleep(100 * time.Millisecond)
	}
	var blocks int64
	if err := conn.QueryRow(ctx, `select blks_hit + blks_read from pg_stat_database where datname = $1`, name).Scan(&blocks); err != nil {
		return 0, fmt.Errorf("read the blocks of the database %s: %w", name, err)
	}
	if blocks <= 0 {
		return 0, fmt.Errorf("the database %s counted %d blocks after a migration of the whole set: its counts were not kept or were reset", name, blocks)
	}
	return blocks, nil
}
