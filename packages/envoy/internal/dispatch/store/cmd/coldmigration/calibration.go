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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

const tailFiles = 300

type calibration struct {
	T, Tr, Tt time.Duration
	B, Br, Bt int64
}

func (m calibration) c() float64 {
	return max(m.Tr.Seconds()/float64(m.Br), m.Tt.Seconds()/float64(m.Bt))
}

func (m calibration) figure(seconds float64) int64 {
	b, t := float64(m.B), m.T.Seconds()
	return int64(math.Floor(min(b*seconds/t, b+(seconds-t)/m.c())))
}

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

func measure(ctx context.Context, serverURL string) ([]string, error) {
	var m calibration
	err := onScratch(ctx, serverURL, func(scratch testdb.Scratch) (err error) {
		if m.T, err = migrate(ctx, scratch.URL(), func(s *store.Store) error { return s.Migrate(ctx) }); err != nil {
			return err
		}
		m.B, err = blocksOf(ctx, serverURL, scratch.Name)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("the set as built: %w", err)
	}
	migrations, err := store.MigrationCount()
	if err != nil {
		return nil, err
	}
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

func onScratch(ctx context.Context, serverURL string, use func(testdb.Scratch) error) (err error) {
	scratch, err := testdb.CreateScratch(ctx, serverURL, "template1", "cold_migration")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, scratch.Drop(ctx, serverURL)) }()
	return use(scratch)
}

func seconds(d time.Duration) string {
	return fmt.Sprintf("%d.%09d", d/time.Second, d%time.Second)
}
