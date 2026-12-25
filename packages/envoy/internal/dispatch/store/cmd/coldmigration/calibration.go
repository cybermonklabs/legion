package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// tailFiles is how many of the newest files the replay applies in its second segment.
const tailFiles = 300

// calibration is one calibration's readings, each a migration's wall time and the shared-buffer
// blocks it hit or read: the cold migration of the set as built (T, B), the replay of the whole
// set without its baselines (Tr, Br), and that replay's newest tailFiles files (Tt, Bt).
type calibration struct {
	T, Tr, Tt time.Duration
	B, Br, Bt int64
}

// c is the dearer cost of a replayed block in seconds, max(Tr / Br, Tt / Bt): the newest files may
// cost more a block than the replay's average.
func (m calibration) c() float64 {
	return max(m.Tr.Seconds()/float64(m.Br), m.Tt.Seconds()/float64(m.Bt))
}

// figure is the most blocks a cold migration may hit or read within seconds, rounded down:
// min(B × n / T, B + (n − T) / c). B × n / T prices every block at the average of the set as
// built, which the baseline lowers, so it alone would let the files above the baseline take the
// migration past n; the second prices each block above B at the replay's dearer cost instead.
func (m calibration) figure(seconds float64) int64 {
	b, t := float64(m.B), m.T.Seconds()
	return int64(math.Floor(min(b*seconds/t, b+(seconds-t)/m.c())))
}

// calibrate is run with --calibrate on the server serverURL names. It prints the binary's build
// information as go version -m prints a binary's, so a race build shows -race=true, then the
// calibration's lines on stdout, and exits exitWithin; or it prints a line on stderr that names why
// it took no measurement, and exits exitUnmeasured. It drops each database it made on every path.
func calibrate(ctx context.Context, serverURL string, stdout, stderr io.Writer) int {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		_, _ = fmt.Fprintln(stderr, "calibration: no measurement: the binary carries no build information, so nothing shows whether it was built with the race detector")
		return exitUnmeasured
	}
	settings := *info
	settings.GoVersion = ""
	_, _ = fmt.Fprintf(stdout, "%s: %s\n\t%s\n", os.Args[0], info.GoVersion, strings.ReplaceAll(strings.TrimSuffix(settings.String(), "\n"), "\n", "\n\t"))
	lines, err := measure(ctx, serverURL)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "calibration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	for _, line := range lines {
		_, _ = fmt.Fprintln(stdout, line)
	}
	return exitWithin
}

// measure takes one calibration on two empty databases of the server serverURL names and answers
// its lines. It migrates the first with Store.Migrate. It replays the whole set without its
// baselines on the second, as that set's own migration rather than Store.Migrate, in two segments:
// through the version tailFiles files below the newest, then, once the first segment's store has
// closed its pool so that its counts reach pg_stat_database and are read, the rest, by a new
// store. Each time is the migrate call's alone; each also loads and checks the set and judges the
// version table, a few percent of it, so c errs high and the figures low.
func measure(ctx context.Context, serverURL string) ([]string, error) {
	replay := pgmigrate.WithoutBaselines(store.Migrations(), "migrations")
	files, err := pgmigrate.LoadBuilt(replay, "migrations")
	if err != nil {
		return nil, fmt.Errorf("the set without its baselines refused: %w", err)
	}
	if len(files) <= tailFiles {
		return nil, fmt.Errorf("the set without its baselines holds %d files, and a calibration replays its newest %d after the rest, so it needs more", len(files), tailFiles)
	}
	tail := files[len(files)-tailFiles:]
	through := files[len(files)-tailFiles-1].Version
	migrations, err := store.MigrationCount()
	if err != nil {
		return nil, err
	}
	var m calibration
	err = onScratch(ctx, serverURL, func(scratch testdb.Scratch) (err error) {
		if m.T, err = migrate(ctx, scratch.URL(), func(s *store.Store) error { return s.Migrate(ctx) }); err != nil {
			return err
		}
		m.B, err = blocksOf(ctx, serverURL, scratch.Name)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("the set as built: %w", err)
	}
	err = onScratch(ctx, serverURL, func(scratch testdb.Scratch) (err error) {
		first, err := migrate(ctx, scratch.URL(), func(s *store.Store) error { return s.MigrateSetThrough(ctx, replay, through) })
		if err != nil {
			return err
		}
		firstBlocks, err := blocksOf(ctx, serverURL, scratch.Name)
		if err != nil {
			return err
		}
		if m.Tt, err = migrate(ctx, scratch.URL(), func(s *store.Store) error { return s.MigrateSet(ctx, replay) }); err != nil {
			return err
		}
		if m.Br, err = blocksOf(ctx, serverURL, scratch.Name); err != nil {
			return err
		}
		m.Tr, m.Bt = first+m.Tt, m.Br-firstBlocks
		if m.Bt <= 0 {
			return fmt.Errorf("the database %s counted %d blocks for its newest %d files: its counts were reset", scratch.Name, m.Bt, tailFiles)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("the whole set without its baselines: %w", err)
	}
	return []string{
		fmt.Sprintf("calibration: the set as built: %d migrations in %s s, %d blocks", migrations, seconds(m.T), m.B),
		fmt.Sprintf("calibration: the whole set without its baselines: %d files in %s s, %d blocks", len(files), seconds(m.Tr), m.Br),
		fmt.Sprintf("calibration: its newest %d files, %d to %d: %s s, %d blocks", len(tail), tail[0].Version, tail[len(tail)-1].Version, seconds(m.Tt), m.Bt),
		fmt.Sprintf("calibration: c = %s s a block", strconv.FormatFloat(m.c(), 'g', -1, 64)),
		fmt.Sprintf("calibration: the 12 s figure is %d blocks; the 20 s figure is %d blocks", m.figure(12), m.figure(20)),
	}, nil
}

// onScratch runs use on an empty database it makes on the server serverURL names, as run makes its
// own, and drops the database after, whatever use answered.
func onScratch(ctx context.Context, serverURL string, use func(testdb.Scratch) error) (err error) {
	scratch, err := testdb.CreateScratch(ctx, serverURL, "template1", "cold_migration")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, scratch.Drop(ctx, serverURL)) }()
	return use(scratch)
}

// seconds is d in seconds with its nanosecond digits.
func seconds(d time.Duration) string {
	return fmt.Sprintf("%d.%09d", d/time.Second, d%time.Second)
}
