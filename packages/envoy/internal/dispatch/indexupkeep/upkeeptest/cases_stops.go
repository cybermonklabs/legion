package upkeeptest

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
)

// caseF: a server that stops during a rebuild.
func (h Harness) caseF(ctx context.Context) (err error) {
	t := table{name: "f_t", hnsw: 2, rows: 20000, optionOff: true}
	u := table{name: "f_u", hnsw: 1, rows: 400, optionOff: true}
	v := table{name: "f_v", hnsw: 1, rows: 400}
	for _, x := range []table{t, u, v} {
		if err = h.makeTable(ctx, x); err != nil {
			return err
		}
	}
	evidence := map[string]any{}
	// Kill the server during a slowed rebuild: its backend runs on and holds the key, a successor
	// starts nothing while it runs, then finds its completion with both OIDs and an unknown duration.
	if err = h.orphanRebuild(ctx, t, evidence); err != nil {
		return err
	}
	// Kill the server during the cycle's slowed cleanup: the successor finds it completed from
	// vacuum_count once its backend ends, and starts no second cleanup.
	if err = h.orphanCleanup(ctx, t, evidence); err != nil {
		return err
	}
	// Kill the server, then terminate the orphan mid-build: the next pass drops its _ccnew, logs an
	// unfinished end, and the cycle rebuilds the index again.
	if err = h.terminatedOrphan(ctx, u, evidence); err != nil {
		return err
	}
	// Another program's slowed REINDEX of a named table's index keeps its _ccnew through every
	// pass and completes; an operator's cancelled one leaves a _ccnew the next pass drops.
	if err = h.foreignBuilds(ctx, v, evidence); err != nil {
		return err
	}
	return h.record("f", evidence)
}

// orphanRebuild is case f's first arm.
func (h Harness) orphanRebuild(ctx context.Context, t table, evidence map[string]any) (err error) {
	before, err := h.read(ctx, t.name)
	if err != nil {
		return err
	}
	release, err := h.holdSnapshot(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, ignoreDone(release())) }()
	first, err := h.start("f-first", qualified(t.name), nil)
	if err != nil {
		return err
	}
	startLine, err := h.waitLine(ctx, "the first rebuild's start", first, 0, indexupkeep.LineStarted, qualified(t.name),
		field("statement", string(indexupkeep.StatementRebuild)))
	if err != nil {
		return errors.Join(err, first.Stop())
	}
	index := unqualified(startLine.Field("index"))
	pid, err := h.backendOf(ctx, storeReindex, t.name)
	if err != nil {
		return errors.Join(err, first.Stop())
	}
	if err = first.Kill(); err != nil {
		return err
	}
	holders, err := h.KeyHolders(ctx)
	if err != nil {
		return err
	}
	if err = judgeOrphanHoldsKey(holders, pid, storeReindex); err != nil {
		return err
	}
	successor, err := h.start("f-successor", qualified(t.name), nil)
	if err != nil {
		return err
	}
	defer stopped(&err, successor)
	if err = h.waitPasses(ctx, successor, 0, 3); err != nil {
		return err
	}
	now, err := h.read(ctx, t.name)
	if err != nil {
		return err
	}
	if err = judgeNoStart("orphan_blocks", after(successor, 0, indexupkeep.LineStarted, qualified(t.name)), before, now); err != nil {
		return err
	}
	mark := from(successor)
	if err = release(); err != nil {
		return err
	}
	if err = h.waitGone(ctx, pid); err != nil {
		return err
	}
	found, err := h.rebuildLine(ctx, successor, mark, t.name, index, indexupkeep.OutcomeCompletedFound)
	if err != nil {
		return failed("found_names_oids", "%v", err)
	}
	rebuilt, err := h.read(ctx, t.name)
	if err != nil {
		return err
	}
	if err = judgeFoundCompletion(found, before.HNSW[index], rebuilt.HNSW[index]); err != nil {
		return err
	}
	// The cycle goes on: the other index is rebuilt and the cleanup completes.
	goesOn, cancel := bounded(ctx, 3*time.Minute)
	defer cancel()
	_, rebuiltErr := h.waitRebuilt(goesOn, t.name, before, t.hnswNames())
	_, _ = h.waitLine(goesOn, "the cycle's cleanup", successor, mark, indexupkeep.LineCleanup, qualified(t.name),
		field("outcome", string(indexupkeep.OutcomeCompleted)))
	if err = judgeCycleGoesOn(rebuiltErr == nil, after(successor, mark, indexupkeep.LineCleanup, qualified(t.name))); err != nil {
		return err
	}
	evidence["orphan_rebuild"] = map[string]any{"pid": pid, "found": found}
	return nil
}

// ignoreDone drops the error of a transaction an earlier commit or a restart already ended.
func ignoreDone(err error) error {
	if err != nil && (errors.Is(err, pgx.ErrTxClosed) || strings.Contains(err.Error(), "conn closed")) {
		return nil
	}
	return err
}

// orphanCleanup is case f's second arm, on the cycle f_t's first arm left at its cleanup.
func (h Harness) orphanCleanup(ctx context.Context, t table, evidence map[string]any) (err error) {
	if err = h.slowVacuums(ctx, true); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, h.slowVacuums(context.WithoutCancel(ctx), false)) }()
	if err = h.grow(ctx, t.name, 3, ""); err != nil {
		return err
	}
	p, err := h.start("f-cleanup", qualified(t.name), nil)
	if err != nil {
		return err
	}
	if _, err = h.waitLine(ctx, "the cycle's cleanup start", p, 0, indexupkeep.LineStarted, qualified(t.name),
		field("statement", string(indexupkeep.StatementCleanup))); err != nil {
		return errors.Join(err, p.Stop())
	}
	pid, err := h.backendOf(ctx, storeCleanup, t.name)
	if err != nil {
		return errors.Join(err, p.Stop())
	}
	records, err := h.TableRecords(ctx)
	if err != nil {
		return errors.Join(err, p.Stop())
	}
	var atStart int64 = -1
	for _, r := range records {
		if r.Table == qualified(t.name) && r.CleanupVacuumCount != nil {
			atStart = *r.CleanupVacuumCount
		}
	}
	if err = p.Kill(); err != nil {
		return err
	}
	if err = h.waitGone(ctx, pid); err != nil {
		return err
	}
	successor, err := h.start("f-cleanup-successor", qualified(t.name), nil)
	if err != nil {
		return err
	}
	defer stopped(&err, successor)
	if _, err = h.waitLine(ctx, "the found cleanup", successor, 0, indexupkeep.LineCleanup, qualified(t.name),
		field("outcome", string(indexupkeep.OutcomeCompletedFound))); err != nil {
		return failed("cleanup_found", "%v", err)
	}
	if err = h.waitPasses(ctx, successor, from(successor), 3); err != nil {
		return err
	}
	count, err := h.vacuumCount(ctx, qualified(t.name))
	if err != nil {
		return err
	}
	started := 0
	for _, l := range after(successor, 0, indexupkeep.LineStarted, qualified(t.name)) {
		if l.Field("statement") == string(indexupkeep.StatementCleanup) {
			started++
		}
	}
	if err = judgeCleanupFound(after(successor, 0, indexupkeep.LineCleanup, qualified(t.name)), started, atStart, count); err != nil {
		return err
	}
	evidence["orphan_cleanup"] = map[string]any{"pid": pid, "vacuum_count_at_start": atStart, "vacuum_count": count}
	return nil
}

// terminatedOrphan is case f's third arm.
func (h Harness) terminatedOrphan(ctx context.Context, u table, evidence map[string]any) (err error) {
	before, err := h.read(ctx, u.name)
	if err != nil {
		return err
	}
	index := u.hnswNames()[0]
	release, err := h.holdSnapshot(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, ignoreDone(release())) }()
	p, err := h.start("f-terminate", qualified(u.name), nil)
	if err != nil {
		return err
	}
	pid, err := h.backendOf(ctx, storeReindex, u.name)
	if err != nil {
		return errors.Join(err, p.Stop())
	}
	if err = p.Kill(); err != nil {
		return err
	}
	if err = h.signal(ctx, "pg_terminate_backend", pid); err != nil {
		return err
	}
	if err = h.waitGone(ctx, pid); err != nil {
		return err
	}
	if err = release(); err != nil {
		return err
	}
	atEnd, err := h.leftovers(ctx, qualified(u.name), []string{index})
	if err != nil {
		return err
	}
	successor, err := h.start("f-terminate-successor", qualified(u.name), nil)
	if err != nil {
		return err
	}
	defer stopped(&err, successor)
	unfinished, err := h.rebuildLine(ctx, successor, 0, u.name, index, indexupkeep.OutcomeUnfinished)
	if err != nil {
		return failed("unfinished_retried", "%v", err)
	}
	if err = h.waitNoLeftover(ctx, successor, 0, qualified(u.name), []string{index}, atEnd); err != nil {
		return err
	}
	waitCtx, cancel := bounded(ctx, 2*time.Minute)
	defer cancel()
	_, rebuildErr := h.waitRebuilt(waitCtx, u.name, before, []string{index})
	if err = judgeUnfinishedRetried(unfinished, after(successor, 0, indexupkeep.LineLeftoverDropped, qualified(u.name)), rebuildErr == nil); err != nil {
		return err
	}
	evidence["terminated_orphan"] = map[string]any{"pid": pid, "unfinished": unfinished, "leftovers_at_end": atEnd}
	return nil
}

// foreignBuilds is case f's fourth arm.
func (h Harness) foreignBuilds(ctx context.Context, v table, evidence map[string]any) (err error) {
	index := v.hnswNames()[0]
	p, err := h.start("f-foreign", qualified(v.name), nil)
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	if _, err = h.waitRecorded(ctx, v.name, v.hnswNames()); err != nil {
		return err
	}
	release, err := h.holdSnapshot(ctx)
	if err != nil {
		return err
	}
	build, err := h.async(ctx, "upkeep-proof-foreign-build", `reindex index concurrently `+qualified(index))
	if err != nil {
		return errors.Join(err, release())
	}
	if err = h.wait(ctx, "the foreign build's _ccnew", func() (bool, error) {
		left, err := h.leftovers(ctx, qualified(v.name), []string{index})
		return len(left) > 0, err
	}); err != nil {
		return errors.Join(err, release())
	}
	mark := from(p)
	var present []bool
	for passes(p, mark) < 5 {
		left, err := h.leftovers(ctx, qualified(v.name), []string{index})
		if err != nil {
			return errors.Join(err, release())
		}
		present = append(present, len(left) > 0)
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), release())
		case <-time.After(200 * time.Millisecond):
		}
	}
	if err = release(); err != nil {
		return err
	}
	buildErr := build.Wait(ctx)
	if err = judgeForeignBuildKept(present, buildErr, after(p, mark, indexupkeep.LineLeftoverDropped, qualified(v.name))); err != nil {
		return err
	}
	// An operator's REINDEX, cancelled mid-build, leaves its _ccnew; the next pass drops it.
	release, err = h.holdSnapshot(ctx)
	if err != nil {
		return err
	}
	operator, err := h.async(ctx, "upkeep-proof-operator", `reindex index concurrently `+qualified(index))
	if err != nil {
		return errors.Join(err, release())
	}
	if err = h.wait(ctx, "the operator's _ccnew", func() (bool, error) {
		left, err := h.leftovers(ctx, qualified(v.name), []string{index})
		return len(left) > 0, err
	}); err != nil {
		return errors.Join(err, release())
	}
	if err = h.signal(ctx, "pg_cancel_backend", operator.PID); err != nil {
		return errors.Join(err, release())
	}
	if operator.Wait(ctx) == nil {
		return errors.Join(errors.New("the operator's cancelled REINDEX completed"), release())
	}
	if err = release(); err != nil {
		return err
	}
	atEnd, err := h.leftovers(ctx, qualified(v.name), []string{index})
	if err != nil {
		return err
	}
	if err = h.waitNoLeftover(ctx, p, from(p), qualified(v.name), []string{index}, atEnd); err != nil {
		return err
	}
	evidence["foreign_build"] = map[string]any{"reads": len(present), "operator_leftovers": atEnd}
	return nil
}

// caseI: cancel, termination and restart.
func (h Harness) caseI(ctx context.Context) (err error) {
	if h.RestartPostgres == nil {
		return errors.New("case i restarts PostgreSQL, and this harness cannot")
	}
	t := table{name: "i_t", hnsw: 1, rows: 20000, optionOff: true}
	if err = h.makeTable(ctx, t); err != nil {
		return err
	}
	index := t.hnswNames()[0]
	table := qualified(t.name)
	evidence := map[string]any{}
	// The cycle's cleanup, after the rebuild arms, runs slowly enough to restart PostgreSQL under it;
	// a vacuum's cost settings do not slow a rebuild.
	if err = h.slowVacuums(ctx, true); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, h.slowVacuums(context.WithoutCancel(ctx), false)) }()
	release, err := h.holdSnapshot(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, ignoreDone(release())) }()
	p, err := h.start("i", table, nil)
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	for _, arm := range []struct {
		predicate, function string
		outcome             indexupkeep.Outcome
	}{
		{"cancel_not_failure", "pg_cancel_backend", indexupkeep.OutcomeCancelled},
		{"terminate_not_failure", "pg_terminate_backend", indexupkeep.OutcomeTerminated},
	} {
		mark := from(p)
		pid, err := h.backendOf(ctx, storeReindex, t.name)
		if err != nil {
			return err
		}
		if err = h.signal(ctx, arm.function, pid); err != nil {
			return err
		}
		ended, err := h.endLine(ctx, p, mark, table, qualified(index))
		if err != nil {
			return failed(arm.predicate, "%v", err)
		}
		atEnd, err := h.leftovers(ctx, table, []string{index})
		if err != nil {
			return err
		}
		again := h.startedAgain(ctx, p, mark, table, qualified(index))
		if err = judgeEnded(arm.predicate, ended, arm.outcome, again); err != nil {
			return err
		}
		if err = h.waitNoLeftover(ctx, p, mark, table, []string{index}, atEnd); err != nil {
			return err
		}
		evidence[arm.predicate] = ended
	}
	// A restart of PostgreSQL during the rebuild, which runs again, held at the snapshot. The restart
	// ends the snapshot's transaction too, so the rebuild that follows completes and the cycle goes on
	// to its cleanup.
	mark := from(p)
	if _, err = h.backendOf(ctx, storeReindex, t.name); err != nil {
		return err
	}
	if err = h.RestartPostgres(ctx); err != nil {
		return err
	}
	// The restart ended the snapshot's transaction; its rollback, which then fails, still gives its
	// connection back to the pool, whose close at the case's end waits for every connection. The
	// restart also ended the pool's idle connections (dropIdle).
	_ = release()
	release = func() error { return nil }
	h.dropIdle(ctx)
	ended, err := h.endLine(ctx, p, mark, table, qualified(index))
	if err != nil {
		return failed("restart_logged", "%v", err)
	}
	atEnd, err := h.leftovers(ctx, table, []string{index})
	if err != nil {
		return err
	}
	if err = judgeEnded("restart_logged", ended, indexupkeep.OutcomeRestart, h.startedAgain(ctx, p, mark, table, qualified(index))); err != nil {
		return err
	}
	if err = h.waitNoLeftover(ctx, p, mark, table, []string{index}, atEnd); err != nil {
		return err
	}
	evidence["restart_rebuild"] = ended
	// A restart during the cycle's slowed cleanup: the next pass logs a restart and the cleanup runs
	// again.
	if _, err = h.waitLine(ctx, "the cleanup's start", p, mark, indexupkeep.LineStarted, table,
		field("statement", string(indexupkeep.StatementCleanup))); err != nil {
		return err
	}
	if _, err = h.backendOf(ctx, storeCleanup, t.name); err != nil {
		return err
	}
	mark = from(p)
	if err = h.RestartPostgres(ctx); err != nil {
		return err
	}
	h.dropIdle(ctx)
	ended, err = h.endLine(ctx, p, mark, table, "")
	if err != nil {
		return failed("restart_logged", "%v", err)
	}
	if err = judgeEnded("restart_logged", ended, indexupkeep.OutcomeRestart, h.startedAgain(ctx, p, mark, table, "")); err != nil {
		return err
	}
	evidence["restart_cleanup"] = ended
	return h.record("i", evidence)
}

// caseJ: failure.
func (h Harness) caseJ(ctx context.Context) (err error) {
	t := table{name: "j_t", hnsw: 1, rows: 400, optionOff: true}
	if err = h.makeTable(ctx, t); err != nil {
		return err
	}
	index := t.hnswNames()[0]
	table := qualified(t.name)
	// A transaction older than the rebuild's snapshot, held past the lowered rebuild wait.
	release, err := h.holdSnapshot(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, ignoreDone(release())) }()
	p, err := h.start("j", table, map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_REBUILD_WAIT": "3s"})
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	ended, err := h.rebuildLine(ctx, p, 0, t.name, index, indexupkeep.OutcomeFailure)
	if err != nil {
		return failed("failure_retried", "%v", err)
	}
	mark := from(p)
	atEnd, err := h.leftovers(ctx, table, []string{index})
	if err != nil {
		return err
	}
	if err = judgeEnded("failure_retried", ended, indexupkeep.OutcomeFailure, h.startedAgain(ctx, p, mark, table, qualified(index))); err != nil {
		return err
	}
	if err = release(); err != nil {
		return err
	}
	if err = h.waitNoLeftover(ctx, p, mark, table, []string{index}, atEnd); err != nil {
		return err
	}
	return h.record("j", map[string]any{"failure": ended, "leftovers_at_end": atEnd})
}
