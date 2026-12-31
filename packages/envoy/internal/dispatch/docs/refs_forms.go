package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const RefsFormsLease = "refs-forms-one-source"

type RefsFormsTick struct {
	Texts     int
	Documents int
	Gone      int
	LiveAhead int
	Unindexed int
	OwedTexts int
	Cursor    refs.Owed
	Full      bool
	// Unfinished says that the pass of a document ended with batches left, so that the next tick
	// comes soon. The cursor moves on past the document all the same: a queue whose ticks have a
	// budget would else stand still until its pass is complete.
	Unfinished bool
}

func (s *Service) RunRefsFormsReconciliation(ctx context.Context, leases duty.Leases, interval time.Duration) {
	duties := newFormsDuty()
	runReconcileAfterEachPass(ctx, s.logger, leases, RefsFormsLease, s.formsDutyIdleWait(), interval, duty.BetweenTicks{}, func(ctx context.Context) time.Duration {
		return s.refsFormsTick(ctx, duties)
	})
}

// formsDutyIdleWait is the forms duty's wait after a pass that left no batch full, and after a
// pass that could not run: BlockIndexReconcileInterval, unless a test set Service.formsDutyIdle.
// Production leaves that field zero.
func (s *Service) formsDutyIdleWait() time.Duration {
	return cmp.Or(s.formsDutyIdle, BlockIndexReconcileInterval)
}

type formsDrain struct {
	queue     refs.OwedQueue
	cursor    refs.Owed
	liveAhead formsLiveAhead
	logged    RefsFormsTick
	// oneShot says nothing writes the queue but its seed, so a pass that finds it empty is the
	// last: done is then set, and the tick reads the queue no more. A bootstrap queue the duty
	// seeds itself is drained only once its seed is finished (oneSourcePass), so a pass of it
	// reads a queue nothing will write again.
	// kept for one release: decisions-ref-repair
	// kept for one release: one-source-ref-repair
	oneShot bool
	done    bool
}

func newFormsDrain(queue refs.OwedQueue) *formsDrain {
	return &formsDrain{queue: queue, liveAhead: newFormsLiveAhead()}
}

// formsDuty is what the forms duty keeps across its ticks: the drains a tick runs one by one,
// each bounded by its batches alone, and the one source rule's own step, which a tick runs last
// under one budget (oneSourceWork).
type formsDuty struct {
	drains []*formsDrain
	// kept for one release: one-source-ref-repair
	one *oneSourceWork
}

// oneSourceWork is the one source rule's work in the forms duty: the drain of its live queue,
// refs_one_source_owed, the seed that owes its bootstrap queue every text stored before this
// release (oneSourceSeeder), and that queue's drain. One pass of the three holds one budget
// between them (oneSourcePass, oneSourceTickBudget).
// kept for one release: one-source-ref-repair
type oneSourceWork struct {
	live, bootstrap *formsDrain
	seeder          *oneSourceSeeder
}

// newFormsDuty is the forms duty's state at a process's start: the drains of the queues a tick
// runs one by one, in that order - the forms queue, the live queue of the Decisions page's
// reading, the store forms queue, the result forms queue, and that page's bootstrap queue, which
// only its seed migration writes - and the one source rule's step, whose live queue, seed and
// bootstrap queue a tick runs last on one budget. The duty stops reading a bootstrap queue once a
// pass finds it empty.
func newFormsDuty() *formsDuty {
	// kept for one release: decisions-ref-repair
	seed := newFormsDrain(refs.RefsDecisionsFormsSeedOwed)
	seed.oneShot = true
	// kept for one release: one-source-ref-repair
	bootstrap := newFormsDrain(refs.RefsOneSourceSeedOwed)
	bootstrap.oneShot = true
	return &formsDuty{
		drains: []*formsDrain{
			newFormsDrain(refs.RefsFormsOwed),
			// kept for one release: decisions-ref-repair
			newFormsDrain(refs.RefsDecisionsFormsOwed),
			// kept for one release: store-forms-ref-repair
			newFormsDrain(refs.RefsStoreFormsOwed),
			// kept for one release: result-forms-ref-repair
			newFormsDrain(refs.RefsResultFormsOwed),
			// kept for one release: decisions-ref-repair
			seed,
		},
		// kept for one release: one-source-ref-repair
		one: &oneSourceWork{
			live:      newFormsDrain(refs.RefsOneSourceOwed),
			bootstrap: bootstrap,
			seeder:    newOneSourceSeeder(),
		},
	}
}

// refsFormsTick runs the forms drains followed by the one-source step.
func (s *Service) refsFormsTick(ctx context.Context, duties *formsDuty) time.Duration {
	wait := s.formsDutyIdleWait()
	for _, drain := range duties.drains {
		if drain.done {
			continue
		}
		if more, _ := s.formsDrainPass(ctx, drain, 0, clock.Real()); more {
			wait = blockIndexStep
		}
		if ctx.Err() != nil {
			return s.formsDutyIdleWait()
		}
	}
	if s.oneSourcePass(ctx, duties.one, oneSourceTickBudget, clock.Real()) {
		wait = blockIndexStep
	}
	return wait
}

// oneSourcePass shares budget, timed on clk, among the live drain, the seed and the bootstrap
// drain: the live drain first, then the seed with what it left, then the bootstrap drain, once the
// seed is finished, with what is left after that.
// kept for one release: one-source-ref-repair
func (s *Service) oneSourcePass(ctx context.Context, w *oneSourceWork, budget time.Duration, clk clock.Clock) bool {
	more, spent := s.formsDrainPass(ctx, w.live, budget, clk)
	if ctx.Err() != nil {
		return false
	}
	left := budget - spent
	if left <= 0 {
		return true
	}
	if !w.seeder.done {
		seeded, err := s.seedOneSource(ctx, w.seeder, left)
		// A context that ended stops the seed as it stops a drain (formsDrainPass): no failure.
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			s.log().Error("dispatch: refs forms seed", "queue", w.bootstrap.queue.Table(), "error", err)
			return more
		}
		if !w.seeder.done {
			return true
		}
		if left -= seeded; left <= 0 {
			return true
		}
	}
	if !w.bootstrap.done {
		pending, _ := s.formsDrainPass(ctx, w.bootstrap, left, clk)
		more = more || pending
	}
	return more
}

// formsDrainPass runs one queue's pass and returns whether it left work and its elapsed time.
func (s *Service) formsDrainPass(ctx context.Context, drain *formsDrain, budget time.Duration, clk clock.Clock) (bool, time.Duration) {
	tick, spent, err := s.reconcileRefsForms(ctx, drain.queue, drain.cursor, drain.liveAhead, budget, clk)
	if ctx.Err() != nil {
		return false, spent
	}
	if err != nil {
		s.log().Error("dispatch: refs forms reconciliation", "queue", drain.queue.Table(), "error", err)
	}
	if tick.Texts > 0 || tick.Documents > 0 || tick.Gone > 0 || tick.LiveAhead != drain.logged.LiveAhead ||
		tick.Unindexed != drain.logged.Unindexed || tick.OwedTexts != drain.logged.OwedTexts {
		s.log().Info("dispatch: refs forms index", "queue", drain.queue.Table(), "texts", tick.Texts,
			"documents", tick.Documents, "gone", tick.Gone, "live_ahead", tick.LiveAhead,
			"unindexed", tick.Unindexed, "owed_texts", tick.OwedTexts)
		drain.logged = tick
	}
	drain.cursor = tick.Cursor
	// kept for one release: decisions-ref-repair
	// kept for one release: one-source-ref-repair
	if drain.oneShot && err == nil && tick.OwedTexts == 0 && !tick.Full {
		drain.done = true
		s.log().Info("dispatch: refs forms index found its bootstrap queue empty, which only its seed writes, and reads it no more",
			"queue", drain.queue.Table())
	}
	return tick.Full || tick.Unfinished, spent
}

func (s *Service) ReconcileRefsForms(ctx context.Context, queue refs.OwedQueue, after refs.Owed, liveAhead formsLiveAhead) (RefsFormsTick, error) {
	tick, _, err := s.reconcileRefsForms(ctx, queue, after, liveAhead, 0, clock.Real())
	return tick, err
}

// reconcileRefsForms is ReconcileRefsForms bounded by budget as well as by its batches: once the
// rows it has taken have run for budget on clk, timed from the pass's start, it ends after the row
// it is on, reports itself full and leaves its cursor there, so the next pass, which comes after
// blockIndexStep, takes the rows after it. A zero budget bounds nothing (ReconcileRefsForms).
//
// Why a time and not a count. A row's cost is that of the text it indexes again, a document's its
// whole markdown and blocks, and a count that keeps one queue's passes short holds another's long;
// a fixed 200 texts every 2 s has no measured cost behind it (INFRA-4847's ruling on #10408). The
// time the one source work may take is the duty's own share of the database (oneSourceTickBudget,
// oneSourcePass). The pass ends after the row that crossed it, so a pass takes at least one row and a
// row is never cut.
// kept for one release: one-source-ref-repair
func (s *Service) reconcileRefsForms(ctx context.Context, queue refs.OwedQueue, after refs.Owed, liveAhead formsLiveAhead, budget time.Duration, clk clock.Clock) (RefsFormsTick, time.Duration, error) {
	if liveAhead.documents == nil {
		liveAhead = newFormsLiveAhead()
	}
	started := clk.Now()
	// elapsed is the time the pass has run on clk, which every return reports once, at its end.
	elapsed := func() time.Duration { return clk.Now().Sub(started) }
	tick := RefsFormsTick{Cursor: after}
	owed, err := refs.ListOwedAfter(ctx, s.store.Pool, queue, after, blockIndexItemBatch)
	if err != nil {
		return tick, elapsed(), err
	}
	tick.Full = len(owed) == blockIndexItemBatch
	taken := owed
	documents := 0
rows:
	for index, source := range owed {
		switch source.Kind {
		case "comment", "ask", "message":
			indexed, err := s.reindexOwed(ctx, source)
			switch {
			case ctx.Err() != nil:
				return tick, elapsed(), ctx.Err()
			case err != nil:
				s.log().Error("dispatch: refs forms index skipped text it could not index",
					"queue", queue.Table(), "kind", source.Kind, "id", source.ID, "error", LoggedError(err))
			case indexed:
				tick.Texts++
			}
		case "artifact":
			document, retired, err := s.latestDocumentVersion(ctx, source.ID)
			switch {
			case ctx.Err() != nil:
				return tick, elapsed(), ctx.Err()
			case err != nil:
				s.log().Error("dispatch: refs forms index skipped a document it could not index",
					"queue", queue.Table(), "artifact", source.ID, "error", LoggedError(err))
			case !retired && s.stillLiveAhead(liveAhead.documents, document):
				tick.LiveAhead++
				liveAhead.rows[document.id] = source
			case documents == blockIndexDocumentBatch:
				taken, tick.Full = owed[:index], true
				break rows
			default:
				documents++
				drained, err := s.drainFormsDocument(ctx, source, document, retired, liveAhead)
				switch {
				case ctx.Err() != nil:
					return tick, elapsed(), ctx.Err()
				case errors.Is(err, errPassUnfinished):
					tick.Unfinished = true
				case errors.Is(err, ErrDocNewerContent):
					s.log().Warn("dispatch: refs forms index skipped a document holding an element this build cannot read",
						"queue", queue.Table(), "artifact", source.ID, "error", LoggedError(err))
				case err != nil:
					s.log().Error("dispatch: refs forms index skipped a document it could not index",
						"queue", queue.Table(), "artifact", source.ID, "error", LoggedError(err))
				default:
					drained.count(&tick)
				}
			}
		default:
			s.log().Error("dispatch: refs forms index skipped a row of a kind it does not drain",
				"queue", queue.Table(), "kind", source.Kind, "id", source.ID)
		}
		tick.Cursor = source
		// kept for one release: one-source-ref-repair
		if budget > 0 && index+1 < len(owed) && clk.Now().Sub(started) >= budget {
			taken, tick.Full = owed[:index+1], true
			break rows
		}
	}
	liveAhead.forgetUnlisted(after, taken, tick.Full)
	if !tick.Full {
		tick.Cursor = refs.Owed{}
	}
	if tick.OwedTexts, err = queue.Count(ctx, s.store.Pool); err != nil {
		return tick, elapsed(), err
	}
	return tick, elapsed(), nil
}

type formsLiveAhead struct {
	documents liveAheadDocuments
	rows      map[string]refs.Owed
}

func newFormsLiveAhead() formsLiveAhead {
	return formsLiveAhead{documents: liveAheadDocuments{}, rows: map[string]refs.Owed{}}
}

func (memo formsLiveAhead) remember(row refs.Owed, document owedDocument) {
	memo.documents[document.id] = document
	memo.rows[document.id] = row
}

func (memo formsLiveAhead) forget(artifactID string) {
	delete(memo.documents, artifactID)
	delete(memo.rows, artifactID)
}

func (memo formsLiveAhead) forgetUnlisted(after refs.Owed, taken []refs.Owed, full bool) {
	listed := make(map[string]struct{}, len(taken))
	for _, row := range taken {
		if row.Kind == "artifact" {
			listed[row.ID] = struct{}{}
		}
	}
	for id, row := range memo.rows {
		if _, found := listed[id]; found {
			continue
		}
		pastAfter := after.EnqueuedAt.IsZero() || after.Before(row)
		upToLast := !full || len(taken) > 0 && !taken[len(taken)-1].Before(row)
		if pastAfter && upToLast {
			memo.forget(id)
		}
	}
}

type formsDocumentDrain int

const (
	formsDocumentIndexed formsDocumentDrain = iota
	formsDocumentGone
	formsDocumentLiveAhead
	formsDocumentUnindexed
)

func (drained formsDocumentDrain) count(tick *RefsFormsTick) {
	switch drained {
	case formsDocumentIndexed:
		tick.Documents++
	case formsDocumentGone:
		tick.Gone++
	case formsDocumentLiveAhead:
		tick.LiveAhead++
	case formsDocumentUnindexed:
		tick.Unindexed++
	}
}

func (s *Service) drainFormsDocument(ctx context.Context, source refs.Owed, document owedDocument, retired bool, liveAhead formsLiveAhead) (formsDocumentDrain, error) {
	liveAhead.forget(document.id)
	if document.version == 0 || retired {
		settled, err := refs.SettleOwed(ctx, s.store.Pool, source)
		if err != nil || !settled {
			return formsDocumentUnindexed, err
		}
		return formsDocumentGone, nil
	}
	if owes, err := s.oweListedDocumentIndex(ctx, source); err != nil || !owes {
		return formsDocumentUnindexed, err
	}
	cold := s.srv.GetDoc(document.id) == nil
	indexed, ahead, err := s.indexOwedDocument(ctx, document, &source)
	switch {
	case err != nil:
		return formsDocumentUnindexed, err
	case ahead:
		if cold && !document.markedAt.IsZero() && s.srv.GetDoc(document.id) == nil {
			liveAhead.remember(source, document)
		}
		return formsDocumentLiveAhead, nil
	case indexed:
		return formsDocumentIndexed, nil
	}
	return formsDocumentUnindexed, nil
}

func (s *Service) oweListedDocumentIndex(ctx context.Context, source refs.Owed) (bool, error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := oweDocumentIndex(ctx, tx, source.ID, s.markingRule); err != nil {
		return false, err
	}
	owes, err := refs.StillOwed(ctx, tx, source)
	if err != nil || !owes {
		return false, err
	}
	return true, tx.Commit(ctx)
}

var latestDocumentVersionRead = `
		select coalesce((select max(v.number) from artifact_versions v
		                 where v.artifact_id = $1::uuid and ` + versions.IsDocument("v") + `), 0),
		       (select p.marked_at from doc_settlements_pending p where p.artifact_id = $1::uuid),
		       exists (select 1 from artifact_retirements r where r.artifact_id = $1::uuid)
	`

func (s *Service) latestDocumentVersion(ctx context.Context, artifactID string) (document owedDocument, retired bool, err error) {
	document = owedDocument{id: artifactID}
	var markedAt *time.Time
	if err := s.store.Pool.QueryRow(ctx, latestDocumentVersionRead, artifactID).Scan(&document.version, &markedAt, &retired); err != nil {
		return owedDocument{}, false, fmt.Errorf("read the latest version of %s: %w", artifactID, err)
	}
	if markedAt != nil {
		document.markedAt = *markedAt
	}
	return document, retired, nil
}
