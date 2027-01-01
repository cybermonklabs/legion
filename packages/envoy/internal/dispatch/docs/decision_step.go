package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

// DecisionStep is the step of this release's boot and of a tick of its own that brings what the
// release before wrote onto the store. Its phases run in
// order:
//
//  1. The backfill (graphcensus.BackfillObjects): the object nodes of every row written before
//     its kind's writer wrote one, in committed batches.
//  2. The catch-up of the events a process of another build appended on a row this build marked
//     (catchUp): its ask.answered, ask.resolved, ask.opened, ask.follower_added and
//     ask.follower_removed, each stated on the ask's node under its own event, from its payload,
//     and never from the row.
//  3. The restore and the conversion (RestoreAndConvert): the gated steps rewritten without
//     `decisions`, then, for each issue that still holds a decisions document or an answered ask
//     whose block left its spec, oldest first and in one transaction each, the restore of those
//     asks into the spec, the conversion of every section of the decisions document, and the
//     document's retirement once it holds none (restoreIssueDecisions). It does nothing while
//     processes.Live lists a process of a commit other than this one's (anotherBuildLive), since
//     any other build can write a row without its node, and a pass that finds one live in an
//     issue's transaction stops there, with that issue rolled back, and starts again once the
//     fleet is one build. It needs the document service (UseDocuments), which writes the
//     documents.
//
// It runs at boot, before the server serves, where only phase 1 runs and a failure stops the boot
// (Boot), and the release before keeps serving through a roll until this process serves. The boot
// reads only what phase 1 needs -
// whether a row stands unmarked
// (graphcensus.ObjectsOwed), and the rows the backfill states - and nothing else: a table no phase 1
// statement reads, held by another transaction, must not keep the process from serving. It then
// runs on a tick of its own (Run) every BlockIndexReconcileInterval for as long as the process
// runs: a process of another build can go live after a tick found nothing to do - a rollback, or a
// process of the release before that starts late - so the tick never stops for want of work.
// Phase 1 has work while a row stands with no node (graphcensus.ObjectsOwed). Phase 2 has work on each
// tick while processes.Live lists a process of another build, once more on the first tick that
// finds the fleet one build, which is also a process's first tick - the window it reads opens
// before this process started, so a restart of a process on a fleet that stood whole never misses
// a write - and again after any pass on which an ask failed. Each tick answers what the restore and
// the conversion owe (DecisionStepOwed), which /healthz answers (Owed). The boot counts none of it,
// since that count reads document_block_versions, which phase 1 never reads: the count stands
// absent until the process's first tick has run.
//
// A tick with no work reads no table whole (probe): it reads the live processes, the newest event
// and whether any document that is not retired owes its block index, each through an index, and
// where events were appended since its last read, a mark of the event log and whether one of them
// is of a write that can move the count of what the restore and the conversion owe (recountOwed),
// which reads those events through their primary key, and the document each version among them
// names by its key. graphcensus.ObjectsOwed reads its kinds' tables to the end when nothing is owed,
// so it runs at boot, on a tick that owes a catch-up, and after a tick that saw another build
// live, until it finds nothing: this build's own create sites write their nodes and markers, so
// only another build writes a row it finds. The count reads whole tables too, so where it read
// zero it is read again only when something can have made it non-zero: another build live, a
// phase of the step run, a block index a document that is not retired owes, or an event of a
// write that can (decisionStepOwedMoved). The events of every other write, which a fleet appends
// all the time, a version of any document but an issue's spec among them, leave the count
// standing, since no write outside the step changes a stored document's slug or issue, or undoes
// its retirement; a write past a retired document's marks is probed apart (retiredDecisionsOwed).
//
// The runner takes a session advisory lock of its own (advisorystore.DecisionStepKey) for phases
// 1 and 2, so two processes do not run them both at once. A booting process waits for it only
// while phase 1 owes a row, so every process has phase 1 behind it before it serves. Where phase 1
// owes nothing, a booting process takes no lock, so a tick that holds the lock for phase 2, or a
// process stalled while it holds it, keeps no boot waiting. A tick that finds the lock held skips,
// since the holder is doing the work. Phase 3 takes a second key of its own
// (advisorystore.DecisionRestoreKey) once phases 1 and 2 are behind it and the first key is
// released, so a process that boots while a pass of phase 3 runs - every owed issue, one
// transaction each - or while someone runs it by hand waits for no part of that pass; a tick that
// finds the second key held skips phase 3. A tick runs no phase 3 after a catch-up that failed: the
// restore's finder reads an answer from its ask's node, and an answer the catch-up did not state
// there would read as none. A failure on one batch of phase 1 rolls back that batch, and one on one
// ask of phase 2 that ask; either is logged with its reason and tried again at the next tick.
// kept for one release: decisions-step
type DecisionStep struct {
	database  *store.Store
	commit    string
	logger    *slog.Logger
	documents *Service
	// kept for one release: decisions-step
	tickStarted time.Time
	// kept for one release: decisions-step
	backfillStatus string
	// kept for one release: catch-up
	catchUpOwed bool
	horizon     *events.Horizon
	marks       []events.Mark
	// kept for one release: catch-up
	caughtUpThrough int64
	// kept for one release: catch-up
	caughtUpAbove []int64
	// kept for one release: catch-up
	windowOpens int64
	// kept for one release: catch-up
	windowRead       bool
	backfillUnknown  bool
	recount          bool
	countedThrough   int64
	countedIndexOwed bool
	countedSchema    pmdoc.Schema
	owed             atomic.Pointer[DecisionStepOwed]
}

// DecisionStepOwed is what the step's last pass found the restore and the conversion owe: the
// decisions documents still standing, the answered asks whose block left their spec, the stored
// lists of gated steps that hold `decisions`, and their sum. /healthz answers the sum alone, as
// `decisions_step_owed` (OwedTotal), which a deploy check reads at zero as the step having nothing
// left to do; each count logs the three parts beside it (recountOwed).
// kept for one release: decisions-step
type DecisionStepOwed struct {
	DecisionsDocuments int64
	AnswersLeftSpec    int64
	GatedStepsLists    int64
	Total              int64
}

// Owed is what the step's last pass found owed, part by part, nil before a tick has counted it -
// and so through the boot, whose pass counts nothing, for as long as
// DISPATCH_TEST_HOLD_DECISIONS_STEP holds the step, and on a nil step.
// kept for one release: decisions-step
func (s *DecisionStep) Owed() *DecisionStepOwed {
	if s == nil {
		return nil
	}
	return s.owed.Load()
}

// OwedTotal is the sum of what the step's last pass found owed (Owed), nil while Owed is.
// kept for one release: decisions-step
func (s *DecisionStep) OwedTotal() *int64 {
	owed := s.Owed()
	if owed == nil {
		return nil
	}
	total := owed.Total
	return &total
}

// kept for one release: decisions-step
func countDecisionStepOwed(ctx context.Context, q store.Queryer) (DecisionStepOwed, error) {
	var owed DecisionStepOwed
	if err := q.QueryRow(ctx, `
		select (select count(*) from decisions_documents()), -- kept for one release: decisions-documents-fn
		       (select count(*) from projects p where 'decisions' = any(p.gated_steps))
	`).Scan(&owed.DecisionsDocuments, &owed.GatedStepsLists); err != nil {
		return DecisionStepOwed{}, fmt.Errorf("count what the decisions step owes: %w", err)
	}
	work, err := graphcensus.ReadRestoreWork(ctx, q)
	if err != nil {
		return DecisionStepOwed{}, fmt.Errorf("count what the decisions step owes: %w", err)
	}
	for _, ask := range work {
		if ask.Shape == graphcensus.RestoreReturns {
			owed.AnswersLeftSpec++
		}
	}
	owed.Total = owed.DecisionsDocuments + owed.AnswersLeftSpec + owed.GatedStepsLists
	return owed, nil
}

// NewDecisionStep is the step of a process serving commit, the commit it registers
// (processes.Instance.Commit), over database, logging through logger: nil writes each line where
// the default logger points as the line is written (logTo), as the document service's Deps.Logger
// does, so the step keeps logger as it is handed and resolves it at each line.
// kept for one release: decisions-step
func NewDecisionStep(database *store.Store, commit string, logger *slog.Logger) *DecisionStep {
	return &DecisionStep{
		database: database, commit: commit, logger: logger,
		catchUpOwed: true, backfillUnknown: true, recount: true, horizon: events.NewHorizon(database.Pool),
	}
}

// kept for one release: decisions-step
func (s *DecisionStep) log() *slog.Logger {
	return logTo(s.logger)
}

// kept for one release: decisions-step
type stepLock struct {
	key  int64
	take func(advisorystore.Mode) advisorystore.Take
}

// kept for one release: decisions-step
var (
	stepPhasesLock  = stepLock{key: advisorystore.DecisionStepKey, take: advisorystore.LockDecisionStep}
	stepRestoreLock = stepLock{key: advisorystore.DecisionRestoreKey, take: advisorystore.LockDecisionRestore}
)

// kept for one release: decisions-step
type stepConn struct {
	conn *pgxpool.Conn
	held *stepLock
}

// kept for one release: decisions-step
func (s *DecisionStep) acquireStepConn(ctx context.Context) (*stepConn, error) {
	conn, err := s.database.Pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("take the decision step's connection: %w", err)
	}
	return &stepConn{conn: conn}, nil
}

// kept for one release: decisions-step
func (c *stepConn) lock(ctx context.Context, lock *stepLock, wait bool) (bool, error) {
	c.held = lock
	if wait {
		if _, err := lock.take(advisorystore.Exclusive).Exec(ctx, c.conn); err != nil {
			return false, duty.CloseSession(c.conn.Conn(), err)
		}
		return true, nil
	}
	locked, err := lock.take(advisorystore.Tried).Try(ctx, c.conn)
	if err != nil {
		return false, duty.CloseSession(c.conn.Conn(), err)
	}
	if !locked {
		c.held = nil
	}
	return locked, nil
}

// kept for one release: decisions-step
func (c *stepConn) release(ctx context.Context, logger *slog.Logger) {
	if c.held == nil {
		store.ReleaseAsNew(ctx, c.conn)
		return
	}
	err := store.FreeUnlockAsNew(ctx, c.conn, c.held.take(advisorystore.Exclusive).Unlock())
	switch {
	case err == nil:
	case errors.Is(err, duty.ErrSessionClosed):
		logTo(logger).Info("dispatch: the decisions step's connection was closed before its unlock; its session ended the lock",
			"key", c.held.key, "error", err)
	default:
		logTo(logger).Error("dispatch: the decisions step's lock was not released; its connection leaves the pool",
			"key", c.held.key, "error", err)
	}
}

// Boot is the step's pass at boot: it runs phase 1 where a row stands unmarked, and waits for the
// step's lock only then. It first reads whether phase 1 owes a row (graphcensus.ObjectsOwed) on the
// shared pool, holding no lock. Where nothing is owed it answers at once, having held no
// connection of the step's (acquireStepConn) and taken no lock, so a tick that holds the lock for
// phase 2, or a process stalled while it holds it, keeps no boot waiting. A row the release before writes after that
// read is a tick's work, as a row written after a read under the lock would be. Where a row is
// owed, it waits for the step's lock and reads ObjectsOwed again, since the holder may have stated
// the row meanwhile, and runs phase 1 where one still stands. It answers a failure of any of
// these, which stops the boot; a row phase 1 leaves because the store holds its node in another
// project is no failure (backfill). It reads nothing else - not whether another build is live, which
// phase 1 does not wait on, and not what the restore and the conversion owe, which the process's
// first tick counts (probe) - so the boot waits on no table phase 1 does not read. Its context is
// marked for the pool's nested-acquire guard (poolguard.WithTransactionTracking), as every entry point
// of the pool's transactions marks its own.
// kept for one release: decisions-step
func (s *DecisionStep) Boot(ctx context.Context) error {
	ctx = poolguard.WithTransactionTracking(ctx)
	owed, err := graphcensus.ObjectsOwed(ctx, s.database)
	if err != nil || !owed {
		return err
	}
	conn, err := s.acquireStepConn(ctx)
	if err != nil {
		return err
	}
	defer conn.release(ctx, s.logger)
	if _, err := conn.lock(ctx, &stepPhasesLock, true); err != nil {
		return fmt.Errorf("take the decision step's lock: %w", err)
	}
	if owed, err = graphcensus.ObjectsOwed(ctx, s.database); err != nil || !owed {
		return err
	}
	return s.backfill(ctx)
}

// Tick is one pass of the step on its tick. It probes what each phase owes first (probe), on the
// shared pool, so a tick with no work - every tick once the fleet is one build and every row is
// stated - costs those probes and holds no connection past them. Otherwise it takes the step's
// lock on the shared pool's connection it holds for the pass (acquireStepConn), skips where
// another process holds it, since the holder is doing the work, and runs each of phases 1 and 2
// with work; then, where phase 3 has work and no catch-up
// of this tick failed, it releases the step's lock and takes phase 3's (takeRestoreLock), and
// runs phase 3, or skips it where another process holds that lock. A failure of a phase is logged
// and tried again at the next tick; it answers a failure of the probes or of a lock. Its context is
// marked for the pool's nested-acquire guard, as Boot's is.
// kept for one release: decisions-step
func (s *DecisionStep) Tick(ctx context.Context) error {
	ctx = poolguard.WithTransactionTracking(ctx)
	work, err := s.probe(ctx)
	if err != nil {
		return err
	}
	// kept for one release: catch-up
	catchUp := work.other || s.catchUpOwed
	owed := s.Owed()
	restore := s.documents != nil && !work.other && owed != nil && owed.Total > 0
	if !work.backfill && !catchUp && !restore {
		return nil
	}
	conn, err := s.acquireStepConn(ctx)
	if err != nil {
		return err
	}
	defer conn.release(ctx, s.logger)
	locked, err := conn.lock(ctx, &stepPhasesLock, false)
	if err != nil {
		return fmt.Errorf("take the decision step's lock: %w", err)
	}
	if !locked {
		return nil
	}
	s.recount = true
	if work.backfill {
		// kept for one release: decisions-step
		if err := s.backfill(ctx); err != nil {
			s.backfillStatus = "failed"
			s.log().Error("dispatch: decisions step backfill; the next tick tries again", "error", err)
		} else {
			s.backfillStatus = "complete"
		}
	}
	// kept for one release: catch-up
	if catchUp {
		failed, err := s.catchUp(ctx)
		if err != nil {
			s.log().Error("dispatch: decisions step catch-up; the next tick tries again", "error", err)
		}
		s.catchUpOwed = work.other || failed || err != nil
		restore = restore && !failed && err == nil
	}
	if !restore {
		return nil
	}
	if restoring, err := conn.takeRestoreLock(ctx, false); err != nil || !restoring {
		return err
	}
	if pass, err := s.RestoreAndConvert(ctx, "", true, false); err != nil {
		s.log().Error("dispatch: decisions step restore and conversion; the next tick tries again", "error", err)
	} else {
		for _, failure := range pass.Failed {
			s.log().Error("dispatch: decisions step restore and conversion of an issue; the next tick tries again",
				"issue", failure.Issue, "error", failure.Err)
		}
	}
	return nil
}

// kept for one release: decisions-step
func (c *stepConn) takeRestoreLock(ctx context.Context, wait bool) (bool, error) {
	if _, err := stepPhasesLock.take(advisorystore.Exclusive).Unlock().Try(ctx, c.conn); err != nil {
		return false, fmt.Errorf("release the decision step's lock: %w", err)
	}
	c.held = nil
	locked, err := c.lock(ctx, &stepRestoreLock, wait)
	if err != nil {
		return false, fmt.Errorf("take the lock of the decision step's third phase: %w", err)
	}
	return locked, nil
}

// UseDocuments gives the step the document service its third phase writes the documents through.
// A process calls it before the step's first tick; until it does, phase 3 does not run.
// kept for one release: decisions-step
func (s *DecisionStep) UseDocuments(documents *Service) {
	s.documents = documents
}

// Run ticks at once and then every interval until ctx ends: each tick starts interval after the
// previous one started, or at once where that one ran longer (runEvery). It panics if interval is
// not positive. It never stops for want of work: a process of another build can go live after a
// tick found none, and the next tick catches up what it writes. A failed tick is logged and
// retried. Each tick notes when it started (tickStarted). Phase 1 streams each ask batch read and
// each committed ask write with that identity, and Run records the end even where phase 1 did not
// run.
// kept for one release: decisions-step
func (s *DecisionStep) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		panic("decisions step interval must be positive")
	}
	runEvery(ctx, clock.Real(), interval, func(ctx context.Context) {
		// kept for one release: decisions-step
		s.tickStarted = time.Now()
		s.backfillStatus = "not_run"
		err := s.Tick(ctx)
		if err != nil && ctx.Err() == nil {
			s.log().Warn("dispatch: decisions step tick; the next tick tries again", "error", err)
		}
		// kept for one release: decisions-step
		s.log().Info("dispatch: decisions step finished tick", "tick_started", s.tickStarted,
			"backfill_status", s.backfillStatus, "succeeded", err == nil, "error", err)
		s.tickStarted = time.Time{}
	})
}

// kept for one release: decisions-step
func runEvery(ctx context.Context, c clock.Clock, interval time.Duration, tick func(context.Context)) {
	for {
		started := c.Now()
		tick(ctx)
		if ctx.Err() != nil {
			return
		}
		if c.Sleep(ctx, interval-c.Now().Sub(started)) != nil {
			return
		}
	}
}

// kept for one release: decisions-step
type decisionStepWork struct {
	backfill bool
	other    bool
}

// kept for one release: decisions-step
func (s *DecisionStep) probe(ctx context.Context) (decisionStepWork, error) {
	var work decisionStepWork
	var err error
	if work.other, err = s.anotherBuildLive(ctx, s.database.Pool); err != nil {
		return decisionStepWork{}, err
	}
	if work.other {
		s.backfillUnknown, s.recount = true, true
	}
	if err := s.recountOwed(ctx, work.other); err != nil {
		return decisionStepWork{}, err
	}
	// kept for one release: catch-up
	if s.backfillUnknown || s.catchUpOwed {
		if work.backfill, err = graphcensus.ObjectsOwed(ctx, s.database); err != nil {
			return decisionStepWork{}, err
		}
		s.backfillUnknown = work.backfill || work.other
	}
	return work, nil
}

// kept for one release: decisions-step
const decisionStepOwedMovers = `('artifact.created', 'artifact.version', 'ask.answered', 'project.created', 'project.updated')`

// kept for one release: decisions-step
var decisionStepOwedMoved = `
	select (select e.id from events e
	        where e.id > $1 and e.type in ` + decisionStepOwedMovers + `
	          and (e.type <> 'artifact.version'
	               or (select 1 from artifacts a
	                   where a.id = ` + store.CastableUUID(`e.payload->>'artifact_id'`) + `
	                     and a.issue_key is not null and a.is_primary
	                   limit 1) is not null)
	        order by e.id limit 1) is not null`

// kept for one release: decisions-step
const retiredDecisionsOwed = `select exists (
	select 1 from artifact_retirements r
	join lateral (
	  select 1 from artifacts a
	  where a.id = r.artifact_id and a.issue_key is not null and a.kind = 'doc'
	    and ` + refs.DecisionsDocumentShape + `
	  limit 1
	) a on true
	where ` + refs.RetiredOwedAgain + `
)`

// kept for one release: decisions-step
var recountProbe = `
		select coalesce((select id from events order by id desc limit 1), 0),
		       exists (select 1 from document_block_versions owed
		               where owed.version is null and not ` + refs.DocumentRetired(`owed.artifact_id`) + `)
	`

// kept for one release: decisions-step
func (s *DecisionStep) recountOwed(ctx context.Context, other bool) error {
	var newest int64
	var indexOwed bool
	if err := s.database.Pool.QueryRow(ctx, recountProbe).Scan(&newest, &indexOwed); err != nil {
		return fmt.Errorf("read whether the decisions step's count can have moved: %w", err)
	}
	last := s.owed.Load()
	standing := last != nil && last.Total == 0 && !s.recount && !indexOwed && !s.countedIndexOwed &&
		s.countedSchema == pmdoc.ServedSchema()
	if standing {
		var retiredOwed bool
		if err := s.database.Pool.QueryRow(ctx, retiredDecisionsOwed).Scan(&retiredOwed); err != nil {
			return fmt.Errorf("read whether a retired decisions document is owed again: %w", err)
		}
		standing = !retiredOwed
	}
	if standing && newest == s.countedThrough {
		return nil
	}
	floor, _, err := s.writerFloor(ctx)
	if err != nil {
		return fmt.Errorf("read which events the decisions step's count reads final: %w", err)
	}
	if standing && newest > s.countedThrough {
		var moved bool
		if err := s.database.Pool.QueryRow(ctx, decisionStepOwedMoved, s.countedThrough).Scan(&moved); err != nil {
			return fmt.Errorf("read whether an event since the decisions step's count can have moved it: %w", err)
		}
		if !moved {
			s.countedThrough = max(s.countedThrough, floor)
			return nil
		}
	}
	type counted struct {
		owed   DecisionStepOwed
		schema pmdoc.Schema
	}
	made, err := UnderTransactionSchema(ctx, func(ctx context.Context) (counted, error) {
		schema := pmdoc.ServedSchema()
		owed, err := countDecisionStepOwed(ctx, s.database.Pool)
		return counted{owed: owed, schema: schema}, err
	})
	if err != nil {
		return err
	}
	owed := made.owed
	s.owed.Store(&owed)
	s.countedSchema = made.schema
	s.log().Info("dispatch: decisions step counted what it owes",
		"owed", owed.Total, "decisions_documents", owed.DecisionsDocuments,
		"answers_left_spec", owed.AnswersLeftSpec, "gated_steps_lists", owed.GatedStepsLists,
		"commit", s.commit)
	s.recount, s.countedThrough, s.countedIndexOwed = other, floor, indexOwed
	return nil
}

// kept for one release: decisions-step
func (s *DecisionStep) backfill(ctx context.Context) error {
	// kept for one release: decisions-step
	done, err := graphcensus.BackfillObjects(graphcensus.WithAskBackfillLogger(ctx, s.logger, s.tickStarted), s.database)
	for _, kind := range done.Kinds {
		if kind.Rows == 0 {
			continue
		}
		line := []any{"kind", kind.Kind, "rows", kind.Rows, "tuples", kind.Tuples, "remaining", kind.Remaining}
		if !kind.Complete && kind.Remaining <= 0 {
			line = line[:len(line)-2]
		}
		// kept for one release: decisions-step
		if !s.tickStarted.IsZero() {
			line = append(line, "tick_started", s.tickStarted)
		}
		s.log().Info("dispatch: decisions step stated rows written before this release on the store", line...)
	}
	if done.Moved != nil {
		s.log().Error("dispatch: decisions step left rows whose node the store holds in another project", "error", done.Moved)
	}
	if err != nil {
		return fmt.Errorf("decisions step, the backfill: %w", err)
	}
	return nil
}

// kept for one release: decisions-step
func (s *DecisionStep) anotherBuildLive(ctx context.Context, q store.Queryer) (bool, error) {
	live, err := processes.Live(ctx, q)
	if err != nil {
		return false, err
	}
	for _, process := range live {
		if process.Commit != s.commit {
			return true, nil
		}
	}
	return false, nil
}

// kept for one release: decisions-step
const decisionStepMarksKept = 8

// kept for one release: decisions-step
func (s *DecisionStep) writerFloor(ctx context.Context) (int64, int64, error) {
	mark, err := s.horizon.Mark(ctx)
	if err != nil {
		return 0, 0, err
	}
	s.marks = slices.Insert(s.marks, 0, mark)
	if len(s.marks) > decisionStepMarksKept {
		s.marks = s.marks[:decisionStepMarksKept]
	}
	floor, ok, err := s.horizon.WriterFloor(ctx, s.marks...)
	if err != nil || ok {
		return floor, mark.Newest, err
	}
	persisted, err := s.horizon.Persisted(ctx)
	return max(floor, persisted), mark.Newest, err
}
