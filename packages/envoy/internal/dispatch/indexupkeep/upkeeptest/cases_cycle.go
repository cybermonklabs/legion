package upkeeptest

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
)

// caseL: the cycle.
func (h Harness) caseL(ctx context.Context) (err error) {
	t := table{name: "l_t", hnsw: 3, btree: 2, rows: 4000}
	if err = h.makeTable(ctx, t); err != nil {
		return err
	}
	name := qualified(t.name)
	evidence := map[string]any{}
	p, err := h.start("l", name, map[string]string{"DISPATCH_INDEX_UPKEEP_RESTART_WINDOW": "8s"})
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	if _, err = h.waitRecorded(ctx, t.name, t.hnswNames()); err != nil {
		return err
	}
	before, err := h.read(ctx, t.name)
	if err != nil {
		return err
	}
	// Two rounds of updates inside h3 alone make h3 due: it grows threefold, h2 twofold at most and h1
	// by half, at unchanged populations.
	mark := from(p)
	if err = h.grow(ctx, t.name, 2, ` where id % 4 = 0`); err != nil {
		return err
	}
	bySize, err := h.bySize(ctx, t.hnswNames())
	if err != nil {
		return err
	}
	// The statistics take the updates' dead tuples a moment after they commit.
	var dead Counters
	if err = h.wait(ctx, "the updates' dead tuples counted", func() (bool, error) {
		var err error
		dead, err = h.TableCounters(ctx, name)
		return dead.DeadTuples > 0, err
	}); err != nil {
		return err
	}
	cleanup, err := h.waitLine(ctx, "the cycle's cleanup", p, mark, indexupkeep.LineCleanup, name,
		field("outcome", string(indexupkeep.OutcomeCompleted)))
	if err != nil {
		return failed("all_rebuilt_first", "%v", err)
	}
	afterCycle, err := h.read(ctx, t.name)
	if err != nil {
		return err
	}
	// A btree index the cycle rebuilt would also be a statement before the cleanup, so it is judged
	// first, under its own predicate.
	if err = judgeBtreeUntouched(before, afterCycle); err != nil {
		return err
	}
	if err = judgeAllRebuiltFirst(bySize, after(p, mark, indexupkeep.LineStarted, name)); err != nil {
		return err
	}
	if moved := changed(before.HNSW, afterCycle.HNSW); len(moved) != len(before.HNSW) {
		return failed("all_rebuilt_first", "the cycle rebuilt %v of %v", moved, t.hnswNames())
	}
	deadAfter, err := h.TableCounters(ctx, name)
	if err != nil {
		return err
	}
	if err = judgeDeadCleared(dead.DeadTuples, deadAfter.DeadTuples); err != nil {
		return err
	}
	lpDead, err := h.DeadItems(ctx, name)
	if err != nil {
		return err
	}
	if err = judgeDeadEntriesGone(dead.DeadTuples, lpDead); err != nil {
		return err
	}
	evidence["cycle"] = map[string]any{"by_size": bySize, "cleanup": cleanup, "dead_before": dead.DeadTuples, "dead_after": deadAfter.DeadTuples,
		"lp_dead_after": lpDead}
	// A cleanup ended by a give-way runs again at the next pass.
	if err = h.slowVacuums(ctx, true); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, h.slowVacuums(context.WithoutCancel(ctx), false)) }()
	mark = from(p)
	if err = h.grow(ctx, t.name, 2, ` where id % 4 = 0`); err != nil {
		return err
	}
	if _, err = h.waitLine(ctx, "the second cycle's cleanup start", p, mark, indexupkeep.LineStarted, name,
		field("statement", string(indexupkeep.StatementCleanup))); err != nil {
		return err
	}
	if _, err = h.backendOf(ctx, storeCleanup, t.name); err != nil {
		return err
	}
	// The running cleanup keeps the slow cost it started with; the one the next pass starts after
	// the give-way, which may connect before the migration commits, runs at the ordinary cost.
	if err = h.slowVacuums(ctx, false); err != nil {
		return err
	}
	if _, err = h.migrate(ctx, "l_alter.up.sql", `alter table `+name+` add column l_migrated integer`); err != nil {
		return err
	}
	rerunCtx, cancelRerun := bounded(ctx, 5*time.Minute)
	defer cancelRerun()
	if _, err = h.waitLine(rerunCtx, "the cleanup run again", p, mark, indexupkeep.LineCleanup, name,
		field("outcome", string(indexupkeep.OutcomeCompleted))); err != nil {
		return failed("cleanup_rerun", "%v", err)
	}
	if err = judgeCleanupRerun(after(p, mark, indexupkeep.LineCleanup, name)); err != nil {
		return err
	}
	// With the lowered restart window, a cycle whose cleanup could not start in time starts again
	// from its first rebuild: the pause, set while the first rebuild waits for a held snapshot, keeps
	// the cycle from going on past the window after that rebuild ends. The table grows under the
	// pause, before the snapshot is held: grow's ANALYZE would wait for a rebuild the snapshot holds,
	// which waits for the harness, a wait no deadlock check sees.
	mark = from(p)
	if err = h.SetPaused(ctx, true); err != nil {
		return err
	}
	if err = h.grow(ctx, t.name, 2, ` where id % 4 = 0`); err != nil {
		return err
	}
	release, err := h.holdSnapshot(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = ignoreDone(release()) }()
	if err = h.SetPaused(ctx, false); err != nil {
		return err
	}
	smallest := bySize[0]
	firstCtx, cancelFirst := bounded(ctx, 2*time.Minute)
	defer cancelFirst()
	if _, err = h.waitLine(firstCtx, "the third cycle's first rebuild", p, mark, indexupkeep.LineStarted, name, field("index", qualified(smallest))); err != nil {
		return err
	}
	if err = h.SetPaused(ctx, true); err != nil {
		return err
	}
	if err = release(); err != nil {
		return err
	}
	if _, err = h.rebuildLine(ctx, p, mark, t.name, smallest, indexupkeep.OutcomeCompleted); err != nil {
		return err
	}
	held, err := h.read(ctx, t.name)
	if err != nil {
		return err
	}
	heldAt := time.Now()
	if err = h.wait(ctx, "the 8 s restart window to pass", func() (bool, error) { return time.Since(heldAt) > 10*time.Second, nil }); err != nil {
		return err
	}
	if err = h.SetPaused(ctx, false); err != nil {
		return err
	}
	waitCtx, cancel := bounded(ctx, 2*time.Minute)
	defer cancel()
	_, rebuildErr := h.waitRebuilt(waitCtx, t.name, held, []string{smallest})
	if err = judgeStaleRestarts(after(p, mark, indexupkeep.LineCycleRestarted, name), rebuildErr == nil); err != nil {
		return err
	}
	return h.record("l", evidence)
}

// bySize is names ordered by their present size, smallest first.
func (h Harness) bySize(ctx context.Context, names []string) ([]string, error) {
	sizes := map[string]int64{}
	for _, n := range names {
		var size int64
		if err := h.DB.Pool.QueryRow(ctx, `select pg_catalog.pg_relation_size($1::regclass)`, qualified(n)).Scan(&size); err != nil {
			return nil, err
		}
		sizes[n] = size
	}
	ordered := slices.Clone(names)
	slices.SortStableFunc(ordered, func(a, b string) int { return int(sizes[a] - sizes[b]) })
	return ordered, nil
}

// caseM: retired and no gauge.
func (h Harness) caseM(ctx context.Context) (err error) {
	t := table{name: "m_t", hnsw: 2, rows: 400, optionOff: true}
	u := table{name: "m_u", hnsw: 1, rows: 400, optionOff: true}
	for _, x := range []table{t, u} {
		if err = h.makeTable(ctx, x); err != nil {
			return err
		}
	}
	retired := t.name + "_h1"
	before, err := h.read(ctx, t.name)
	if err != nil {
		return err
	}
	p, err := h.start("m-retired", qualified(t.name), map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_RETIRED": qualified(retired)})
	if err != nil {
		return err
	}
	if _, err = h.waitLine(ctx, "the cycle's cleanup", p, 0, indexupkeep.LineCleanup, qualified(t.name),
		field("outcome", string(indexupkeep.OutcomeCompleted))); err != nil {
		return errors.Join(err, p.Stop())
	}
	now, err := h.read(ctx, t.name)
	if err != nil {
		return errors.Join(err, p.Stop())
	}
	started := after(p, 0, indexupkeep.LineStarted, qualified(t.name))
	if err = p.Stop(); err != nil {
		return err
	}
	if now.HNSW[t.name+"_h2"] == before.HNSW[t.name+"_h2"] {
		return failed("retired_kept", "the cycle did not rebuild %s_h2, the index the list does not name", t.name)
	}
	if err = judgeRetiredKept(before.HNSW[retired], now.HNSW[retired], started, retired); err != nil {
		return err
	}
	// A server with no gauge starts no rebuild and says so once.
	ungauged, err := h.start("m-no-gauge", qualified(u.name), map[string]string{"DISPATCH_TEST_DATABASE_GAUGE_FILE": ""})
	if err != nil {
		return err
	}
	defer stopped(&err, ungauged)
	if err = h.waitPasses(ctx, ungauged, 0, 5); err != nil {
		return err
	}
	if err = judgeNoGaugeOnce(Lines(ungauged.Logs(), indexupkeep.LineNoGauge, ""), after(ungauged, 0, indexupkeep.LineStarted, qualified(u.name))); err != nil {
		return err
	}
	return h.record("m", map[string]any{"retired": retired, "starts": started})
}

// warningEnv lowers the cycle deadline and the telemetry age to seconds.
var warningEnv = map[string]string{"DISPATCH_INDEX_UPKEEP_CYCLE_DEADLINE": "5s", "DISPATCH_DATABASE_GAUGE_FAILING_AGE": "5s"}

func withEnv(base map[string]string, extra map[string]string) map[string]string {
	env := map[string]string{}
	for k, v := range base {
		env[k] = v
	}
	for k, v := range extra {
		env[k] = v
	}
	return env
}

// warnedOverWindow waits for passes after mark and returns the warnings with message on table (any
// table where it is empty) and the passes the window held.
func (h Harness) warnedOverWindow(ctx context.Context, p Process, message, table string, n int) ([]Line, int, error) {
	mark := from(p)
	if err := h.waitPasses(ctx, p, mark, n); err != nil {
		return nil, 0, err
	}
	return after(p, mark, message, table), passes(p, mark), nil
}

// caseN: warnings.
func (h Harness) caseN(ctx context.Context) (err error) {
	t := table{name: "n_t", hnsw: 1, rows: 400, optionOff: true}
	if err = h.makeTable(ctx, t); err != nil {
		return err
	}
	name := qualified(t.name)
	evidence := map[string]any{}
	// A cycle the disk guard holds at every pass, with good readings: past its deadline the overdue
	// warning is logged at each pass, with its due time and what held it.
	if err = WriteGauge(h.GaugeFile, gaugeDiskShort()); err != nil {
		return err
	}
	p, err := h.start("n", name, warningEnv)
	if err != nil {
		return err
	}
	if _, err = h.waitLine(ctx, "the first overdue warning", p, 0, indexupkeep.LineOverdue, name, nil); err != nil {
		return errors.Join(failed("warned_each_pass", "%v", err), p.Stop())
	}
	overdue, n, err := h.warnedOverWindow(ctx, p, indexupkeep.LineOverdue, name, 4)
	if err != nil {
		return errors.Join(err, p.Stop())
	}
	if err = judgeWarnedEachPass("warned_each_pass", overdue, n); err != nil {
		return errors.Join(err, p.Stop())
	}
	first := overdue[0]
	if first.Field("due_at") == "" || first.Field("held") == "" {
		return errors.Join(failed("warned_each_pass", "the overdue warning lacks its due time or what held it: %s", first), p.Stop())
	}
	// The gauge then fails: past the telemetry age the warning is logged at each pass, with its last
	// error and its last good time.
	if err = WriteGauge(h.GaugeFile, gaugeError()); err != nil {
		return errors.Join(err, p.Stop())
	}
	if _, err = h.waitLine(ctx, "the first telemetry warning", p, 0, indexupkeep.LineGaugeFailing, "", nil); err != nil {
		return errors.Join(failed("warned_each_pass", "%v", err), p.Stop())
	}
	failing, n, err := h.warnedOverWindow(ctx, p, indexupkeep.LineGaugeFailing, "", 4)
	if err != nil {
		return errors.Join(err, p.Stop())
	}
	if err = judgeWarnedEachPass("warned_each_pass", failing, n); err != nil {
		return errors.Join(err, p.Stop())
	}
	if failing[0].Field("last_error") == "" || failing[0].Field("last_good_at") == "" {
		return errors.Join(failed("warned_each_pass", "the telemetry warning lacks its last error or last good time: %s", failing[0]), p.Stop())
	}
	evidence["overdue"], evidence["failing"] = first, failing[0]
	if err = p.Stop(); err != nil {
		return err
	}
	// With the disk guard refusing at every pass, two restarts: the overdue warning measures from
	// the original due time and names the same blocking reason. Through the restarts the harness
	// holds the maintenance key, so each restarted server's passes end before its guards and every
	// overdue line it writes takes what held the cycle from the record alone.
	if err = WriteGauge(h.GaugeFile, gaugeDiskShort()); err != nil {
		return err
	}
	beforeRestarts, err := h.lastWarning(ctx, "n-hold", name, indexupkeep.LineOverdue, warningEnv)
	if err != nil {
		return err
	}
	releaseKey, err := h.holdKey(ctx)
	if err != nil {
		return err
	}
	for i := 1; i <= 2; i++ {
		again, err := h.lastWarning(ctx, fmt.Sprintf("n-hold-%d", i), name, indexupkeep.LineOverdue, warningEnv)
		if err != nil {
			return errors.Join(err, releaseKey())
		}
		if err = judgeAgesSurvive("ages_survive_restart", "due_at", beforeRestarts, again); err != nil {
			return errors.Join(err, releaseKey())
		}
		if err = judgeHoldSurvives(beforeRestarts, again); err != nil {
			return errors.Join(err, releaseKey())
		}
	}
	if err = releaseKey(); err != nil {
		return err
	}
	// A gauge that never answers, configured fresh, and two restarts: the telemetry warning measures
	// from the original first pass with that gauge.
	never := filepath.Join(filepath.Dir(h.GaugeFile), "never-answers.json")
	if err = WriteGauge(never, gaugeError()); err != nil {
		return err
	}
	neverEnv := withEnv(warningEnv, map[string]string{"DISPATCH_TEST_DATABASE_GAUGE_FILE": never})
	firstNever, err := h.lastWarning(ctx, "n-never", "", indexupkeep.LineGaugeFailing, neverEnv)
	if err != nil {
		return err
	}
	if firstNever.Field("never_answered") != "true" {
		return failed("ages_survive_restart", "a gauge that never answered is not reported so: %s", firstNever)
	}
	for i := 1; i <= 2; i++ {
		again, err := h.lastWarning(ctx, fmt.Sprintf("n-never-%d", i), "", indexupkeep.LineGaugeFailing, neverEnv)
		if err != nil {
			return err
		}
		if err = judgeAgesSurvive("ages_survive_restart", "first_pass_at", firstNever, again); err != nil {
			return err
		}
	}
	evidence["restarts"] = map[string]any{"overdue": beforeRestarts, "never_answered": firstNever}
	return h.record("n", evidence)
}

// lastWarning starts a server, waits for two warnings with message after its start, stops it, and
// returns the last one.
func (h Harness) lastWarning(ctx context.Context, label, table, message string, env map[string]string) (Line, error) {
	p, err := h.start(label, qualified("n_t"), env)
	if err != nil {
		return "", err
	}
	var last Line
	waitErr := h.wait(ctx, "two warnings of "+label, func() (bool, error) {
		lines := after(p, 0, message, table)
		if len(lines) < 2 {
			return false, nil
		}
		last = lines[len(lines)-1]
		return true, nil
	})
	return last, errors.Join(waitErr, p.Stop())
}

// caseO: shared memory refused.
func (h Harness) caseO(ctx context.Context) (err error) {
	// The case needs the scratch server's own shared memory: posix segments in a /dev/shm of known
	// size, so a build memory one GiB past it is refused at once with 53100 and fills nothing: 2 GB
	// against the builds Job sidecar's 1 GiB, and more on a host's larger /dev/shm. It reads both
	// from the server.
	var dsm string
	if err = h.DB.Pool.QueryRow(ctx, `select current_setting('dynamic_shared_memory_type')`).Scan(&dsm); err != nil {
		return err
	}
	shm, err := h.serverShm(ctx)
	if err != nil {
		return err
	}
	memory := shm>>30 + 1
	if dsm != "posix" || shm <= 0 || memory<<30 > indexupkeep.BuildMemoryCeiling {
		return fmt.Errorf("case o needs dynamic_shared_memory_type posix and a /dev/shm whose size plus one GiB is a build memory of at most %d bytes on the scratch server; it reads %q and %d bytes",
			indexupkeep.BuildMemoryCeiling, dsm, shm)
	}
	t := table{name: "o_t", hnsw: 1, rows: 500, optionOff: true, parallel: 2}
	if err = h.makeTable(ctx, t); err != nil {
		return err
	}
	name := qualified(t.name)
	index := t.hnswNames()[0]
	p, err := h.start("o", name, map[string]string{"DISPATCH_INDEX_UPKEEP_BUILD_WORKERS": "2", "DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": fmt.Sprintf("%dGB", memory)})
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	refused, err := h.rebuildLine(ctx, p, 0, t.name, index, indexupkeep.OutcomeFailure)
	if err != nil {
		return failed("refusal_retried", "%v", err)
	}
	mark := from(p)
	atEnd, err := h.leftovers(ctx, name, []string{index})
	if err != nil {
		return err
	}
	if err = h.waitNoLeftover(ctx, p, mark, name, []string{index}, atEnd); err != nil {
		return err
	}
	err = h.wait(ctx, "the refused rebuild tried again", func() (bool, error) {
		return len(after(p, 0, indexupkeep.LineStarted, name)) >= 2, nil
	})
	if judged := judgeRefusalRetried(after(p, 0, indexupkeep.LineRebuild, name), after(p, 0, indexupkeep.LineStarted, name), index, "2"); judged != nil {
		return errors.Join(judged, err)
	}
	return h.record("o", map[string]any{"refused": refused, "dsm": dsm, "shm_bytes": shm, "build_memory_gb": memory, "leftovers_at_end": atEnd})
}

// serverShm is the size of the scratch server's own /dev/shm, read with df through the server, which
// needs a login that may run programs (pg_execute_server_program or superuser).
func (h Harness) serverShm(ctx context.Context) (int64, error) {
	tx, err := h.DB.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err = tx.Exec(ctx, `create temporary table upkeep_shm (line text) on commit drop`); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `copy upkeep_shm from program 'df -B1 --output=size /dev/shm'`); err != nil {
		return 0, fmt.Errorf("read the scratch server's /dev/shm: %w", err)
	}
	var lines []string
	rows, err := tx.Query(ctx, `select line from upkeep_shm`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var l string
		if err = rows.Scan(&l); err != nil {
			return 0, err
		}
		lines = append(lines, strings.TrimSpace(l))
	}
	if err = rows.Err(); err != nil || len(lines) < 2 {
		return 0, errors.Join(err, fmt.Errorf("df printed %q", lines))
	}
	return strconv.ParseInt(lines[len(lines)-1], 10, 64)
}

// caseP: past the deadline.
func (h Harness) caseP(ctx context.Context) (err error) {
	t := table{name: "p_t", hnsw: 1, rows: 400, optionOff: true}
	if err = h.makeTable(ctx, t); err != nil {
		return err
	}
	name := qualified(t.name)
	index := t.hnswNames()[0]
	const deadline = 10 * time.Second
	// The rebuild waits for a transaction held for 30 s: past the deadline, inside the rebuild wait.
	release, err := h.holdSnapshot(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = ignoreDone(release()) }()
	p, err := h.start("p", name, map[string]string{"DISPATCH_INDEX_UPKEEP_CYCLE_DEADLINE": deadline.String()})
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	if _, err = h.backendOf(ctx, storeReindex, t.name); err != nil {
		return err
	}
	due, err := h.cycleDueAt(ctx, name)
	if err != nil {
		return err
	}
	if due.IsZero() {
		return errors.New("the record holds no due time for the cycle")
	}
	// Wait until the deadline has passed, then watch the passes until the 30 s hold ends.
	if err = h.wait(ctx, "the deadline", func() (bool, error) { return time.Since(due) > deadline, nil }); err != nil {
		return err
	}
	mark := from(p)
	if err = h.wait(ctx, "the held transaction's 30 s", func() (bool, error) { return time.Since(due) > 30*time.Second, nil }); err != nil {
		return err
	}
	overdue, windowPasses := after(p, mark, indexupkeep.LineOverdue, name), passes(p, mark)
	if err = release(); err != nil {
		return err
	}
	rebuild, err := h.endLine(ctx, p, 0, name, qualified(index))
	if err != nil {
		return failed("runs_past_deadline", "%v", err)
	}
	// A cycle whose rebuild did not complete may never reach its cleanup: the wait is bounded.
	cleanupCtx, cancel := bounded(ctx, 2*time.Minute)
	defer cancel()
	cleanup, cleanupErr := h.waitLine(cleanupCtx, "the cycle's cleanup", p, 0, indexupkeep.LineCleanup, name, nil)
	if judged := judgeRunsPastDeadline(overdue, windowPasses, rebuild, cleanup); judged != nil {
		return errors.Join(judged, cleanupErr)
	}
	return h.record("p", map[string]any{"due_at": due, "overdue": len(overdue), "passes": windowPasses, "rebuild": rebuild, "cleanup": cleanup})
}
