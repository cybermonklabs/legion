package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const tailFiles = 300

func calibrate(ctx context.Context, serverURL, file, commit, job, runner string, stdout, stderr io.Writer) int {
	before := readProc("loadavg")
	if os.Getenv("COLD_LINE") != "" {
		return line(ctx, serverURL, stdout, stderr)
	}
	record, tail, err := measure(ctx, serverURL)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "calibration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	record.Commit, record.Job, record.Runner, record.Race = commit, job, runner, raceDetector
	describeMachine(&record, readProc("cpuinfo"), before)
	for _, line := range []string{
		fmt.Sprintf("the newest baseline of %s is %s", commit, record.Baseline),
		fmt.Sprintf("the runner class is %s; the race detector is on: %t", record.Runner, record.Race),
		fmt.Sprintf("the processor is %s, and the process can use %d of its CPUs", record.Processor, runtime.NumCPU()),
		fmt.Sprintf("the load average before the measurement was %s", record.Load),
		fmt.Sprintf("the set as built: %d migrations in %s s, %d blocks", record.Set.Files, seconds(record.Set.Time), record.Set.Blocks),
		fmt.Sprintf("the whole set without its baselines: %d files in %s s, %d blocks", record.Replay.Files, seconds(record.Replay.Time), record.Replay.Blocks),
		fmt.Sprintf("its newest %d files, %d to %d: %s s, %d blocks", record.Newest.Files, tail[0].Version, tail[len(tail)-1].Version, seconds(record.Newest.Time), record.Newest.Blocks),
		fmt.Sprintf("c = %s s a block", strconv.FormatFloat(record.Cost(), 'g', -1, 64)),
		fmt.Sprintf("the figures count each time %.3f times, for a machine as slow as those of ci", record.LoadFactor()),
		fmt.Sprintf("the %d s figure is %d blocks; the %d s figure is %d blocks", calibration.Mark, record.Figure(calibration.Mark), calibration.Limit, record.Figure(calibration.Limit)),
	} {
		_, _ = fmt.Fprintf(stdout, "calibration: %s\n", line)
	}
	if err := os.WriteFile(file, record.Text(), 0o644); err != nil {
		_, _ = fmt.Fprintf(stderr, "calibration: the record is not written: %v\n", err)
		return exitUnmeasured
	}
	return exitWithin
}

func measure(ctx context.Context, serverURL string) (record calibration.Record, tail []pgmigrate.Migration, err error) {
	set, err := store.EmbeddedMigrations()
	if err != nil {
		return record, nil, fmt.Errorf("the embedded set: %w", err)
	}
	baseline, err := baselineToMeasure(set)
	if err != nil {
		return record, nil, err
	}
	record.Baseline = baseline.Name
	record.Set.Files = migrationCount(set)
	err = onScratch(ctx, serverURL, func(scratch testdb.Scratch) (err error) {
		if record.Set.Time, err = migrate(ctx, scratch.URL(), func(s *store.Store) error { return s.Migrate(ctx) }); err != nil {
			return err
		}
		record.Set.Blocks, err = blocksOf(ctx, serverURL, scratch.Name)
		return err
	})
	if err != nil {
		return record, nil, fmt.Errorf("the set as built: %w", err)
	}
	files, err := replay(ctx, serverURL, pgmigrate.WithoutBaselines(store.Migrations(), "migrations"), tailFiles, &record)
	if err != nil {
		return record, nil, fmt.Errorf("the set without its baselines: %w", err)
	}
	return record, files[len(files)-tailFiles:], nil
}

func replay(ctx context.Context, serverURL string, set fs.FS, newest int, record *calibration.Record) ([]pgmigrate.Migration, error) {
	load := func() ([]pgmigrate.Migration, error) { return pgmigrate.LoadBuilt(set, "migrations") }
	files, err := load()
	if err != nil {
		return nil, err
	}
	if len(files) <= newest {
		return nil, fmt.Errorf("it holds %d files, and a calibration replays its newest %d after the rest, so it needs more", len(files), newest)
	}
	runThrough := func(version int) (run calibration.Migration, err error) {
		err = onScratch(ctx, serverURL, func(scratch testdb.Scratch) (err error) {
			if run.Time, err = migrate(ctx, scratch.URL(), func(s *store.Store) error {
				_, err := s.MigrateLoaded(ctx, load, pgmigrate.Through(version))
				return err
			}); err != nil {
				return err
			}
			run.Blocks, err = blocksOf(ctx, serverURL, scratch.Name)
			return err
		})
		return run, err
	}
	whole, err := runThrough(math.MaxInt)
	if err != nil {
		return nil, err
	}
	older, err := runThrough(files[len(files)-newest-1].Version)
	if err != nil {
		return nil, fmt.Errorf("without its newest %d files: %w", newest, err)
	}
	record.Replay = calibration.Migration{Files: len(files), Time: whole.Time, Blocks: whole.Blocks}
	record.Newest = calibration.Migration{Files: newest, Time: whole.Time - older.Time, Blocks: whole.Blocks - older.Blocks}
	if record.Newest.Time <= 0 || record.Newest.Blocks <= 0 {
		return nil, fmt.Errorf("the whole set took %s s and %d blocks, and without its newest %d files %s s and %d blocks, which is no less", seconds(whole.Time), whole.Blocks, newest, seconds(older.Time), older.Blocks)
	}
	return files, nil
}

func baselineToMeasure(set []pgmigrate.Migration) (pgmigrate.Migration, error) {
	baseline, ok := pgmigrate.NewestBaseline(set)
	if !ok {
		return baseline, errors.New("the set holds no baseline")
	}
	gone := pgmigrate.CoveredWithoutFile(set)
	if len(gone) == 0 {
		return baseline, nil
	}
	covers := baseline.Baseline.Covers
	first := covers[slices.IndexFunc(covers, func(c pgmigrate.Covered) bool { return c.Version == gone[0] })]
	return baseline, fmt.Errorf("the set lacks %d of the %d files that its newest baseline %s covers, the first of them %s, and a calibration replays each of them: `%s --calibrate` prints the lines that put them on the scratch branch", len(gone), len(covers), baseline.Name, first.Identity.Name, calibration.CutCommand)
}

func onScratch(ctx context.Context, serverURL string, use func(testdb.Scratch) error) (err error) {
	scratch, err := testdb.CreateScratch(ctx, serverURL, "template1", "cold_migration")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, scratch.Drop(ctx, serverURL)) }()
	return use(scratch)
}

func describeMachine(record *calibration.Record, cpuinfo, loadavg string) {
	record.Processor, record.Load = processorOf(cpuinfo), lastMinuteOf(loadavg)
}

func processorOf(cpuinfo string) string {
	for line := range strings.Lines(cpuinfo) {
		if name, model, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(name) == "model name" {
			return strings.TrimSpace(model)
		}
	}
	return "unknown"
}

func lastMinuteOf(loadavg string) string {
	lastMinute, _, ok := strings.Cut(loadavg, " ")
	if !ok {
		return "unknown"
	}
	return lastMinute
}

func readProc(name string) string {
	text, err := os.ReadFile("/proc/" + name)
	if err != nil {
		return ""
	}
	return string(text)
}

func seconds(d time.Duration) string {
	return fmt.Sprintf("%d.%09d", d/time.Second, d%time.Second)
}

type without struct {
	fs.FS
	name string
}

func (w without) Open(name string) (fs.File, error) {
	if strings.HasSuffix(name, w.name) {
		return nil, fs.ErrNotExist
	}
	return w.FS.Open(name)
}

func (w without) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(w.FS, name)
	return slices.DeleteFunc(entries, func(e fs.DirEntry) bool { return e.Name() == w.name }), err
}

func (w without) ReadFile(name string) ([]byte, error) {
	if strings.HasSuffix(name, w.name) {
		return nil, fs.ErrNotExist
	}
	return fs.ReadFile(w.FS, name)
}

func line(ctx context.Context, serverURL string, stdout, stderr io.Writer) int {
	set, err := store.EmbeddedMigrations()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitUnmeasured
	}
	newest, _ := pgmigrate.NewestBaseline(set)
	sets := []struct {
		name    string
		fsys    fs.FS
		through int
	}{
		{"A", store.Migrations(), math.MaxInt},
		{"B", without{store.Migrations(), newest.Name}, math.MaxInt},
		{"C", pgmigrate.WithoutBaselines(store.Migrations(), "migrations"), math.MaxInt},
		{"D", store.Migrations(), newest.Version},
		{"E", store.Migrations(), -100},
		{"R", pgmigrate.WithoutBaselines(store.Migrations(), "migrations"), 0},
	}
	for round := 1; round <= 3; round++ {
		for _, s := range sets {
			load := func() ([]pgmigrate.Migration, error) { return pgmigrate.LoadBuilt(s.fsys, "migrations") }
			files, err := load()
			if err != nil {
				_, _ = fmt.Fprintln(stderr, s.name, err)
				return exitUnmeasured
			}
			through := s.through
			switch through {
			case 0:
				through = files[1222].Version
			case -100:
				through = files[len(files)-101].Version
			}
			newest100 := ""
			applied := pgmigrate.PlanRun(files, nil, pgmigrate.Through(through)).Len()
			from := "no baseline"
			if b, ok := pgmigrate.NewestBaseline(files); ok {
				from = b.Name
			}
			avg := lastMinuteOf(readProc("loadavg"))
			var run calibration.Migration
			if err := onScratch(ctx, serverURL, func(scratch testdb.Scratch) (err error) {
				if run.Time, err = migrate(ctx, scratch.URL(), func(st *store.Store) error {
					_, err := st.MigrateLoaded(ctx, load, pgmigrate.Through(through))
					return err
				}); err != nil {
					return err
				}
				if run.Blocks, err = blocksOf(ctx, serverURL, scratch.Name); err != nil || s.name != "A" {
					return err
				}
				conn, err := testdb.Connect(ctx, urlFlag, scratch.URL())
				if err != nil {
					return err
				}
				defer func() { _ = conn.Close(ctx) }()
				return conn.QueryRow(ctx, "select format(' newest100 %s s from the start of the first of %s files to the start of the last', extract(epoch from max(applied_at) - min(applied_at)), count(*)) from public.schema_migrations where version >= $1", files[len(files)-100].Version).Scan(&newest100)
			}); err != nil {
				_, _ = fmt.Fprintln(stderr, s.name, err)
				return exitUnmeasured
			}
			_, _ = fmt.Fprintf(stdout, "LINE %s round %d from %s files %d blocks %d seconds %s load %s processor %s race %t%s\n", s.name, round, from, applied, run.Blocks, seconds(run.Time), avg, processorOf(readProc("cpuinfo")), raceDetector, newest100)
		}
	}
	return exitWithin
}
