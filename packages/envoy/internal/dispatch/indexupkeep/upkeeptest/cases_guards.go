package upkeeptest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// The gauge readings of case d, each refusing a rebuild of a scratch table on one guard.

// gaugeDiskShort leaves 4 KiB above the reserve of a 100 GiB disk, below any scratch index's need,
// while room to grow would cover every need a thousand times.
func gaugeDiskShort() Gauge {
	g := Passing()
	g.QuotaBytes, g.SettingsBytes = 100*gib, 100*gib
	g.UsedBytes = 100*gib - (5+4)*gib - 4096 // the reserve of 100 GiB is MIN(5 + 100/25, 25) GiB
	g.GrowableBytes = 1000 * gib
	return g
}

// gaugeLoadAtBar is a fresh 15-minute reading at 60% of 32 cores, the bar itself.
func gaugeLoadAtBar() Gauge {
	g := Passing()
	for i := range g.Samples {
		g.Samples[i].Utilization = 0.6
	}
	return g
}

// gaugeStale is a quiet reading whose newest sample is 7 minutes old.
func gaugeStale() Gauge {
	g := Passing()
	g.Samples = nil
	for minute := 7; minute <= 21; minute++ {
		g.Samples = append(g.Samples, GaugeSample{Age: fmt.Sprintf("%dm", minute), Utilization: 0.05, ReservedCores: 32})
	}
	return g
}

// gaugeTier is samples of 32 reserved cores at 40%, 12.8 busy cores, against an instance whose
// tier now has 16 cores: busy cores read per sample refuse at the bar of 9.6; the same utilization
// times the 16 current cores, 6.4, would admit.
func gaugeTier() Gauge {
	g := Passing()
	g.CurrentCores = 16
	for i := range g.Samples {
		g.Samples[i].Utilization, g.Samples[i].ReservedCores = 0.4, 32
	}
	return g
}

func gaugeError() Gauge {
	g := Passing()
	g.Error = "the fixed gauge answers an error"
	return g
}

// refusedOn waits for passes after the gauge or condition is set and judges every refusal of the
// table after mark on guard, with the reading fields want.
func (h Harness) refusedOn(ctx context.Context, p Process, mark int, name string, predicate string, guard indexupkeep.Guard, want map[string]string) ([]Line, error) {
	if err := h.waitPasses(ctx, p, mark, 3); err != nil {
		return nil, err
	}
	refusals := after(p, mark, indexupkeep.LineRefused, qualified(name))
	// A pass that began before the condition was set may still name the guard before it.
	if len(refusals) > 1 && refusals[0].Field("guard") != string(guard) {
		refusals = refusals[1:]
	}
	return refusals, judgeRefusal(predicate, guard, refusals, after(p, mark, indexupkeep.LineStarted, qualified(name)), want)
}

// caseD: guards.
func (h Harness) caseD(ctx context.Context) (err error) {
	target := table{name: "d_t", hnsw: 1, rows: 400, optionOff: true}
	side := table{name: "d_side", rows: 2000}
	owed := table{name: "d_owed", hnsw: 1, rows: 400, optionOff: true}
	for _, t := range []table{target, side, owed} {
		if err = h.makeTable(ctx, t); err != nil {
			return err
		}
	}
	before, err := h.read(ctx, target.name)
	if err != nil {
		return err
	}
	evidence := map[string]any{}
	if err = WriteGauge(h.GaugeFile, gaugeDiskShort()); err != nil {
		return err
	}
	p, err := h.start("d-guards", qualified(target.name), nil)
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	for _, phase := range []struct {
		predicate string
		gauge     Gauge
		guard     indexupkeep.Guard
		want      map[string]string
	}{
		{"disk_present_only", gaugeDiskShort(), indexupkeep.GuardDisk,
			map[string]string{"free_bytes": "", "reserve_bytes": "", "need_bytes": "", "growable_bytes": "", "disk_factor": ""}},
		{"load_at_bar", gaugeLoadAtBar(), indexupkeep.GuardLoad, map[string]string{"busy_cores": "", "bar": ""}},
		{"load_fresh", gaugeStale(), indexupkeep.GuardLoad, map[string]string{"newest_sample": ""}},
		{"busy_per_sample", gaugeTier(), indexupkeep.GuardLoad, map[string]string{"busy_cores": "", "current_cores": "16"}},
		{"gauge_error_refuses", gaugeError(), indexupkeep.GuardGauge, map[string]string{"error": ""}},
	} {
		if err = WriteGauge(h.GaugeFile, phase.gauge); err != nil {
			return err
		}
		refusals, judged := h.refusedOn(ctx, p, from(p), target.name, phase.predicate, phase.guard, phase.want)
		if judged != nil {
			return judged
		}
		if phase.predicate == "busy_per_sample" {
			busy, _ := strconv.ParseFloat(refusals[len(refusals)-1].Field("busy_cores"), 64)
			if math.Abs(busy-12.8) > 0.01 {
				return failed("busy_per_sample", "busy cores %v, want 12.8: 32 reserved cores at 40%%", busy)
			}
		}
		evidence[phase.predicate] = refusals[len(refusals)-1]
	}
	// Another concurrent index build in this database: a build of the harness's own, held at its
	// old-snapshot wait, refuses the rebuild while the failing gauge still stands, then alone.
	hold, err := h.holdSnapshot(ctx)
	if err != nil {
		return err
	}
	build, err := h.async(ctx, "upkeep-proof-other-build", `create index concurrently d_side_b9 on `+qualified(side.name)+` (id)`)
	if err != nil {
		return errors.Join(err, hold())
	}
	err = h.wait(ctx, "the other build in pg_stat_progress_create_index", func() (bool, error) {
		var n int
		err := h.DB.Pool.QueryRow(ctx, `select count(*) from pg_catalog.pg_stat_progress_create_index
			where datname = pg_catalog.current_database() and pid = $1`, build.PID).Scan(&n)
		return n > 0, err
	})
	if err != nil {
		return errors.Join(err, hold())
	}
	if err = WriteGauge(h.GaugeFile, Passing()); err != nil {
		return errors.Join(err, hold())
	}
	refusals, judged := h.refusedOn(ctx, p, from(p), target.name, "other_builds_refuses", indexupkeep.GuardOtherBuilds, nil)
	if judged != nil {
		return errors.Join(judged, hold())
	}
	evidence["other_builds_refuses"] = refusals[len(refusals)-1]
	// The pause, set while that build still runs, comes first.
	if err = h.SetPaused(ctx, true); err != nil {
		return errors.Join(err, hold())
	}
	if err = hold(); err != nil {
		return err
	}
	if err = build.Wait(ctx); err != nil {
		return fmt.Errorf("the other build: %w", err)
	}
	if refusals, err = h.refusedOn(ctx, p, from(p), target.name, "pause_refuses", indexupkeep.GuardPause, nil); err != nil {
		return err
	}
	evidence["pause_refuses"] = refusals[len(refusals)-1]
	if err = p.Stop(); err != nil {
		return err
	}
	// A table past the freeze's threshold: the freezing guard reads the freeze's own threshold, here
	// one every relation passes, and the freeze runs beside the refusals.
	if err = h.SetPaused(ctx, false); err != nil {
		return err
	}
	freezing, err := h.start("d-freezing", qualified(target.name), map[string]string{
		"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD": "1", "DISPATCH_TEST_HNSW_FREEZE_INTERVAL": "1s"})
	if err != nil {
		return err
	}
	if refusals, err = h.refusedOn(ctx, freezing, 0, target.name, "freezing_refuses", indexupkeep.GuardFreezing,
		map[string]string{"oldest_relation": "", "oldest_age": ""}); err != nil {
		return errors.Join(err, freezing.Stop())
	}
	evidence["freezing_refuses"] = refusals[len(refusals)-1]
	runs := Lines(freezing.Logs(), "dispatch: HNSW freeze", "")
	if err = freezing.Stop(); err != nil {
		return err
	}
	if err = judgeFreezeRuns(runs); err != nil {
		return err
	}
	// A concurrent build in another database of the instance refuses nothing, and with free disk
	// that covers the need and a fresh reading under the bar, the rebuild starts.
	other, done, err := h.otherDatabaseBuild(ctx)
	if err != nil {
		return err
	}
	last, err := h.start("d-admitted", qualified(target.name), nil)
	if err != nil {
		return errors.Join(err, done())
	}
	waitCtx, cancel := bounded(ctx, 2*time.Minute)
	defer cancel()
	_, waitErr := h.waitRebuilt(waitCtx, target.name, before, target.hnswNames())
	refusals = after(last, 0, indexupkeep.LineRefused, qualified(target.name))
	started := after(last, 0, indexupkeep.LineStarted, qualified(target.name))
	err = errors.Join(done(), last.Stop())
	if judged := judgeOtherDatabaseIgnored(refusals, started); judged != nil {
		return errors.Join(judged, waitErr, err)
	}
	if judged := judgeAdmitted("admitted_when_clear", started); judged != nil || waitErr != nil {
		return errors.Join(judged, failedOr("admitted_when_clear", waitErr), err)
	}
	if err != nil {
		return err
	}
	evidence["other_database"] = other
	// An owed cycle cleanup starts under each guard of a rebuild but the pause, which holds it.
	pause, err := h.cleanupUnderGuards(ctx, owed)
	if err != nil {
		return err
	}
	evidence["cleanup_started_under"] = pause
	return h.record("d", evidence)
}

// failedOr is err as a failure of predicate, or nil.
func failedOr(predicate string, err error) error {
	if err == nil {
		return nil
	}
	return failed(predicate, "%v", err)
}

// otherDatabaseBuild makes a database of its own on the instance and starts a concurrent index build
// there, held at its old-snapshot wait by a transaction of that database, and returns the database's
// name and the function that lets the build end, waits for it and drops the database.
func (h Harness) otherDatabaseBuild(ctx context.Context) (string, func() error, error) {
	name, err := testdb.NewDatabaseName("upkeep_other")
	if err != nil {
		return "", nil, err
	}
	if err = h.exec(ctx, `create database `+pgx.Identifier{name}.Sanitize()); err != nil {
		return "", nil, err
	}
	drop := func() error {
		return h.exec(context.WithoutCancel(ctx), `drop database if exists `+pgx.Identifier{name}.Sanitize()+` with (force)`)
	}
	// The database runs with JIT off, as production's does (docs/testing.md, "A database a Go test
	// creates"); the setting reaches each session that connects after it, so it comes first.
	if err = h.exec(ctx, testdb.WithoutJIT(name)); err != nil {
		return "", nil, errors.Join(err, drop())
	}
	config := h.DB.Pool.Config().ConnConfig.Copy()
	config.Database = name
	holder, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return "", nil, errors.Join(err, drop())
	}
	builder, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		holder.Close(context.Background())
		return "", nil, errors.Join(err, drop())
	}
	closeAll := func() {
		holder.Close(context.Background())
		builder.Close(context.Background())
	}
	for _, sql := range []string{`create table t (id integer)`, `insert into t select generate_series(1, 1000)`} {
		if _, err = builder.Exec(ctx, sql); err != nil {
			closeAll()
			return "", nil, errors.Join(err, drop())
		}
	}
	tx, err := holder.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err == nil {
		_, err = tx.Exec(ctx, `select 1`)
	}
	if err != nil {
		closeAll()
		return "", nil, errors.Join(err, drop())
	}
	done := make(chan error, 1)
	pid := builder.PgConn().PID()
	go func() {
		_, err := builder.Exec(context.WithoutCancel(ctx), `create index concurrently t_id on t (id)`)
		done <- err
	}()
	err = h.wait(ctx, "the other database's build in progress", func() (bool, error) {
		var n int
		err := h.DB.Pool.QueryRow(ctx, `select count(*) from pg_catalog.pg_stat_progress_create_index where pid = $1 and datname = $2`,
			pid, name).Scan(&n)
		return n > 0, err
	})
	finish := func() error {
		commitErr := tx.Commit(context.Background())
		buildErr := <-done
		closeAll()
		return errors.Join(commitErr, buildErr, drop())
	}
	if err != nil {
		return "", nil, errors.Join(err, finish())
	}
	return name, finish, nil
}

// cleanupUnderGuards makes table's cycle cleanup owed once per guard of a rebuild, sets the guard,
// lifts the pause and reads whether the cleanup started; then makes it owed again under the pause
// alone. It returns, by guard, whether the cleanup started.
func (h Harness) cleanupUnderGuards(ctx context.Context, t table) (map[indexupkeep.Guard]bool, error) {
	if err := WriteGauge(h.GaugeFile, Passing()); err != nil {
		return nil, err
	}
	if err := h.SetPaused(ctx, true); err != nil {
		return nil, err
	}
	normal := map[string]string{}
	freeze := map[string]string{"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD": "1", "DISPATCH_TEST_HNSW_FREEZE_INTERVAL": "1s"}
	p, err := h.start("d-owed", qualified(t.name), normal)
	if err != nil {
		return nil, err
	}
	startedUnder := map[indexupkeep.Guard]bool{}
	round := 0
	owe := func() error {
		if round > 0 {
			if err := h.grow(ctx, t.name, 3, ""); err != nil {
				return err
			}
		}
		round++
		mark := from(p)
		release, err := h.holdSnapshot(ctx)
		if err != nil {
			return err
		}
		if err = h.SetPaused(ctx, false); err != nil {
			return errors.Join(err, release())
		}
		if _, err = h.waitLine(ctx, "the owed table's rebuild started", p, mark, indexupkeep.LineStarted, qualified(t.name),
			field("statement", string(indexupkeep.StatementRebuild))); err != nil {
			return errors.Join(err, release())
		}
		if err = h.SetPaused(ctx, true); err != nil {
			return errors.Join(err, release())
		}
		if err = release(); err != nil {
			return err
		}
		if _, err = h.rebuildLine(ctx, p, mark, t.name, t.hnswNames()[0], indexupkeep.OutcomeCompleted); err != nil {
			return err
		}
		return h.wait(ctx, "the cleanup owed", func() (bool, error) { return h.owedCleanup(ctx, qualified(t.name), t.hnswNames()) })
	}
	tryCleanup := func(guard indexupkeep.Guard) error {
		mark := from(p)
		if err := h.SetPaused(ctx, false); err != nil {
			return err
		}
		waitCtx, cancel := bounded(ctx, time.Minute)
		defer cancel()
		_, err := h.waitLine(waitCtx, "the owed cleanup's start", p, mark, indexupkeep.LineStarted, qualified(t.name),
			field("statement", string(indexupkeep.StatementCleanup)))
		startedUnder[guard] = err == nil
		if err == nil {
			_, err = h.waitLine(ctx, "the owed cleanup's end", p, mark, indexupkeep.LineCleanup, qualified(t.name), nil)
		} else {
			err = nil
		}
		return errors.Join(err, h.SetPaused(ctx, true))
	}
	stop := func() error { return p.Stop() }
	defer func() { _ = stop() }()
	for _, phase := range []struct {
		guard indexupkeep.Guard
		set   func() (func() error, error)
	}{
		{indexupkeep.GuardDisk, func() (func() error, error) { return nil, WriteGauge(h.GaugeFile, gaugeDiskShort()) }},
		{indexupkeep.GuardLoad, func() (func() error, error) { return nil, WriteGauge(h.GaugeFile, gaugeLoadAtBar()) }},
		{indexupkeep.GuardGauge, func() (func() error, error) { return nil, WriteGauge(h.GaugeFile, gaugeError()) }},
		{indexupkeep.GuardOtherBuilds, func() (func() error, error) {
			hold, err := h.holdSnapshot(ctx)
			if err != nil {
				return nil, err
			}
			build, err := h.async(ctx, "upkeep-proof-other-build", fmt.Sprintf(`create index concurrently d_side_c%d on %s (kind)`, round, qualified("d_side")))
			if err != nil {
				return nil, errors.Join(err, hold())
			}
			err = h.wait(ctx, "the other build in progress", func() (bool, error) {
				var n int
				err := h.DB.Pool.QueryRow(ctx, `select count(*) from pg_catalog.pg_stat_progress_create_index where pid = $1`, build.PID).Scan(&n)
				return n > 0, err
			})
			return func() error { return errors.Join(hold(), build.Wait(ctx)) }, err
		}},
		{indexupkeep.GuardFreezing, func() (func() error, error) {
			if err := p.Stop(); err != nil {
				return nil, err
			}
			var err error
			p, err = h.start("d-owed-freezing", qualified(t.name), freeze)
			return func() error {
				if err := p.Stop(); err != nil {
					return err
				}
				var err error
				p, err = h.start("d-owed-again", qualified(t.name), normal)
				return err
			}, err
		}},
	} {
		if err = owe(); err != nil {
			return nil, err
		}
		lift, err := phase.set()
		if err != nil {
			return nil, err
		}
		if err = tryCleanup(phase.guard); err != nil {
			return nil, err
		}
		if lift != nil {
			if err = lift(); err != nil {
				return nil, err
			}
		}
		if err = WriteGauge(h.GaugeFile, Passing()); err != nil {
			return nil, err
		}
	}
	// Under the pause alone, the owed cleanup waits.
	if err = owe(); err != nil {
		return nil, err
	}
	mark := from(p)
	if err = h.waitPasses(ctx, p, mark, 5); err != nil {
		return nil, err
	}
	paused := len(after(p, mark, indexupkeep.LineStarted, qualified(t.name))) > 0
	if err = h.SetPaused(ctx, false); err != nil {
		return nil, err
	}
	return startedUnder, judgeCleanupPauseOnly(startedUnder, paused)
}

// caseE: one worker for the cleanup.
func (h Harness) caseE(ctx context.Context) (err error) {
	t := table{name: "e_t", hnsw: 1, btree: 2, rows: 40000, optionOff: true}
	if err = h.makeTable(ctx, t); err != nil {
		return err
	}
	// Dead tuples give the cleanup's index passes work, and two btree indexes of over 512 kB make
	// the table eligible for a parallel vacuum, which only PARALLEL 0 refuses.
	if err = h.exec(ctx, `update `+qualified(t.name)+` set padding = 'q' where id % 3 = 0`); err != nil {
		return err
	}
	if err = h.slowVacuums(ctx, true); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, h.slowVacuums(context.WithoutCancel(ctx), false)) }()
	p, err := h.start("e", qualified(t.name), nil)
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	cleanupWorkers, rebuildWorkers, samples := 0, 0, 0
	err = h.wait(ctx, "the cleanup's end, sampling its workers", func() (bool, error) {
		rows, err := h.DB.Pool.Query(ctx, `select a.application_name,
			(select count(*) from pg_catalog.pg_stat_activity w where w.leader_pid = a.pid and w.backend_type = 'parallel worker')
			from pg_catalog.pg_stat_activity a where a.state = 'active' and a.application_name = any($1)`,
			[]string{storeReindex, storeCleanup})
		if err != nil {
			return false, err
		}
		type count struct {
			application string
			workers     int
		}
		counts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (count, error) {
			var c count
			return c, row.Scan(&c.application, &c.workers)
		})
		if err != nil {
			return false, err
		}
		for _, c := range counts {
			if c.application == storeCleanup {
				samples++
				cleanupWorkers = max(cleanupWorkers, c.workers)
			} else {
				rebuildWorkers = max(rebuildWorkers, c.workers)
			}
		}
		return len(after(p, 0, indexupkeep.LineCleanup, qualified(t.name))) > 0, nil
	})
	if err != nil {
		return err
	}
	if err = judgeOneWorker(cleanupWorkers, rebuildWorkers, samples); err != nil {
		return err
	}
	return h.record("e", map[string]any{"samples": samples, "cleanup_workers": cleanupWorkers, "rebuild_workers": rebuildWorkers})
}
