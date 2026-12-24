package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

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
	owed             atomic.Pointer[DecisionStepOwed]
}

// kept for one release: decisions-step
type DecisionStepOwed struct {
	DecisionsDocuments int64
	AnswersLeftSpec    int64
	GatedStepsLists    int64
	Total              int64
}

// kept for one release: decisions-step
func (s *DecisionStep) Owed() *DecisionStepOwed {
	if s == nil {
		return nil
	}
	return s.owed.Load()
}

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
const decisionStepLock int64 = 0x4444454349534E53

// kept for one release: decisions-step
const decisionRestoreLock int64 = 0x44524553544F5245

// kept for one release: decisions-step
type stepConn struct {
	conn *pgxpool.Conn
	held int64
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
func (c *stepConn) lock(ctx context.Context, key int64, wait bool) (bool, error) {
	c.held = key
	if wait {
		batch := &pgx.Batch{}
		batch.Queue(store.LiftDefaultStatementTimeout)
		batch.Queue(`select pg_advisory_lock($1)`, key)
		if err := c.conn.SendBatch(ctx, batch).Close(); err != nil {
			return false, err
		}
		return true, nil
	}
	var locked bool
	if err := c.conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, key).Scan(&locked); err != nil {
		return false, err
	}
	if !locked {
		c.held = 0
	}
	return locked, nil
}

// kept for one release: decisions-step
func (c *stepConn) release(logger *slog.Logger) {
	if c.held == 0 {
		c.conn.Release()
		return
	}
	err := duty.FreeSessionLock(c.conn, `select pg_advisory_unlock($1)`, c.held)
	switch {
	case err == nil:
	case errors.Is(err, duty.ErrSessionClosed):
		logTo(logger).Info("dispatch: the decisions step's connection was closed before its unlock; its session ended the lock",
			"key", c.held, "error", err)
	default:
		logTo(logger).Error("dispatch: the decisions step's lock was not released; its connection leaves the pool",
			"key", c.held, "error", err)
	}
}

// kept for one release: decisions-step
func (s *DecisionStep) Boot(ctx context.Context) error {
	ctx = poolguard.WithTransactionTracking(ctx)
	owed, err := graphcensus.AsksOwed(ctx, s.database)
	if err != nil || !owed {
		return err
	}
	conn, err := s.acquireStepConn(ctx)
	if err != nil {
		return err
	}
	defer conn.release(s.logger)
	if _, err := conn.lock(ctx, decisionStepLock, true); err != nil {
		return fmt.Errorf("take the decision step's lock: %w", err)
	}
	if owed, err = graphcensus.AsksOwed(ctx, s.database); err != nil || !owed {
		return err
	}
	return s.backfill(ctx)
}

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
	defer conn.release(s.logger)
	locked, err := conn.lock(ctx, decisionStepLock, false)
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
	if _, err := c.conn.Exec(ctx, `select pg_advisory_unlock($1)`, decisionStepLock); err != nil {
		return false, fmt.Errorf("release the decision step's lock: %w", err)
	}
	c.held = 0
	locked, err := c.lock(ctx, decisionRestoreLock, wait)
	if err != nil {
		return false, fmt.Errorf("take the lock of the decision step's third phase: %w", err)
	}
	return locked, nil
}

// kept for one release: decisions-step
func (s *DecisionStep) UseDocuments(documents *Service) {
	s.documents = documents
}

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
		if work.backfill, err = graphcensus.AsksOwed(ctx, s.database); err != nil {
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
	standing := last != nil && last.Total == 0 && !s.recount && !indexOwed && !s.countedIndexOwed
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
	owed, err := countDecisionStepOwed(ctx, s.database.Pool)
	if err != nil {
		return err
	}
	s.owed.Store(&owed)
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
	done, err := graphcensus.BackfillAsks(graphcensus.WithAskBackfillLogger(ctx, s.logger, s.tickStarted), s.database)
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
