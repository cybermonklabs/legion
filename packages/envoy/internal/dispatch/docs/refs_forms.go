package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const RefsFormsLease = "refs-forms-result"

type RefsFormsTick struct {
	Texts     int
	Documents int
	Gone      int
	LiveAhead int
	Unindexed int
	OwedTexts int
	Cursor    refs.Owed
	Full      bool
}

func (s *Service) RunRefsFormsReconciliation(ctx context.Context, leases duty.Leases) {
	ctx = poolguard.WithTransactionTracking(ctx)
	drains := newFormsDrains()
	duty.RunLeasedAfterEachPassTo(ctx, s.logger, leases, RefsFormsLease, BlockIndexReconcileInterval, func(ctx context.Context, _ time.Duration) time.Duration {
		return s.refsFormsTick(ctx, drains)
	})
}

type formsDrain struct {
	queue     refs.OwedQueue
	cursor    refs.Owed
	liveAhead formsLiveAhead
	logged    RefsFormsTick
	// kept for one release: decisions-ref-repair
	oneShot bool
	done    bool
}

func newFormsDrain(queue refs.OwedQueue) *formsDrain {
	return &formsDrain{queue: queue, liveAhead: newFormsLiveAhead()}
}

func newFormsDrains() []*formsDrain {
	// kept for one release: decisions-ref-repair
	seed := newFormsDrain(refs.RefsDecisionsFormsSeedOwed)
	seed.oneShot = true
	return []*formsDrain{
		newFormsDrain(refs.RefsFormsOwed),
		// kept for one release: decisions-ref-repair
		newFormsDrain(refs.RefsDecisionsFormsOwed),
		// kept for one release: store-forms-ref-repair
		newFormsDrain(refs.RefsStoreFormsOwed),
		// kept for one release: result-forms-ref-repair
		newFormsDrain(refs.RefsResultFormsOwed),
		// kept for one release: decisions-ref-repair
		seed,
	}
}

func (s *Service) refsFormsTick(ctx context.Context, drains []*formsDrain) time.Duration {
	wait := BlockIndexReconcileInterval
	for _, drain := range drains {
		// kept for one release: decisions-ref-repair
		if drain.done {
			continue
		}
		if s.formsDrainPass(ctx, drain) {
			wait = blockIndexStep
		}
		if ctx.Err() != nil {
			return BlockIndexReconcileInterval
		}
	}
	return wait
}

func (s *Service) formsDrainPass(ctx context.Context, drain *formsDrain) bool {
	tick, err := s.ReconcileRefsForms(ctx, drain.queue, drain.cursor, drain.liveAhead)
	if ctx.Err() != nil {
		return false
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
	if drain.oneShot && err == nil && tick.OwedTexts == 0 && !tick.Full {
		drain.done = true
		s.log().Info("dispatch: refs forms index found its bootstrap queue empty, which only its migration writes, and reads it no more",
			"queue", drain.queue.Table())
	}
	return tick.Full
}

func (s *Service) ReconcileRefsForms(ctx context.Context, queue refs.OwedQueue, after refs.Owed, liveAhead formsLiveAhead) (RefsFormsTick, error) {
	if liveAhead.documents == nil {
		liveAhead = newFormsLiveAhead()
	}
	tick := RefsFormsTick{Cursor: after}
	owed, err := refs.ListOwedAfter(ctx, s.store.Pool, queue, after, blockIndexItemBatch)
	if err != nil {
		return tick, err
	}
	tick.Full = len(owed) == blockIndexItemBatch
	taken := owed
	documents := 0
rows:
	for index, source := range owed {
		switch source.Kind {
		case "comment", "ask", "message":
			indexed, err := refs.ReindexOwed(ctx, s.store.Pool, source, s.origins)
			switch {
			case ctx.Err() != nil:
				return tick, ctx.Err()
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
				return tick, ctx.Err()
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
					return tick, ctx.Err()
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
	}
	liveAhead.forgetUnlisted(after, taken, tick.Full)
	if !tick.Full {
		tick.Cursor = refs.Owed{}
	}
	if tick.OwedTexts, err = queue.Count(ctx, s.store.Pool); err != nil {
		return tick, err
	}
	return tick, nil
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
	if err := oweDocumentIndex(ctx, s.store.Pool, source.ID, s.markingRule); err != nil {
		return formsDocumentUnindexed, err
	}
	cold := s.srv.GetDoc(document.id) == nil
	// The roll-forward step's memo is the block-index loop's, which this drain does not hold.
	indexed, ahead, _, err := s.indexOwedDocument(ctx, document, &source)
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
