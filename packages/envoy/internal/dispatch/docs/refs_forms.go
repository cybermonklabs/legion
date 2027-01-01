package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const RefsFormsLease = "refs-forms-scope"

type RefsFormsTick struct {
	Texts     int
	Scopes    int
	Documents int
	Gone      int
	LiveAhead int
	Unindexed int
	OwedTexts int
	Cursor    refs.Owed
	Full      bool
	// Unfinished says that the pass of a document ended with batches left, so that the next tick
	// comes soon. The cursor moves on past the document all the same: the rows after it would else
	// wait until its pass is complete.
	Unfinished bool
}

func (s *Service) RunRefsFormsReconciliation(ctx context.Context, leases duty.Leases, interval time.Duration) {
	drain := newFormsDrain()
	runReconcileAfterEachPass(ctx, s.logger, leases, RefsFormsLease, s.formsDutyIdleWait(), interval, duty.BetweenTicks{}, func(ctx context.Context) time.Duration {
		return s.refsFormsTick(ctx, drain)
	})
}

// formsDutyIdleWait is the forms duty's wait after a pass that left no batch full, and after a
// pass that could not run: BlockIndexReconcileInterval, unless a test set Service.formsDutyIdle.
// Production leaves that field zero.
func (s *Service) formsDutyIdleWait() time.Duration {
	return cmp.Or(s.formsDutyIdle, BlockIndexReconcileInterval)
}

type formsDrain struct {
	cursor    refs.Owed
	liveAhead formsLiveAhead
	logged    RefsFormsTick
}

func newFormsDrain() *formsDrain {
	return &formsDrain{liveAhead: newFormsLiveAhead()}
}

func (s *Service) refsFormsTick(ctx context.Context, drain *formsDrain) time.Duration {
	tick, err := s.reconcileRefsForms(ctx, drain.cursor, drain.liveAhead)
	if ctx.Err() != nil {
		return s.formsDutyIdleWait()
	}
	if err != nil {
		s.log().Error("dispatch: refs forms reconciliation", "error", err)
	}
	if tick.Texts > 0 || tick.Scopes > 0 || tick.Documents > 0 || tick.Gone > 0 || tick.LiveAhead != drain.logged.LiveAhead ||
		tick.Unindexed != drain.logged.Unindexed || tick.OwedTexts != drain.logged.OwedTexts {
		s.log().Info("dispatch: refs forms index", "texts", tick.Texts, "scopes", tick.Scopes,
			"documents", tick.Documents, "gone", tick.Gone, "live_ahead", tick.LiveAhead,
			"unindexed", tick.Unindexed, "owed_texts", tick.OwedTexts)
		drain.logged = tick
	}
	drain.cursor = tick.Cursor
	if tick.Full || tick.Unfinished {
		return blockIndexStep
	}
	return s.formsDutyIdleWait()
}

func (s *Service) reconcileRefsForms(ctx context.Context, after refs.Owed, liveAhead formsLiveAhead) (RefsFormsTick, error) {
	if liveAhead.documents == nil {
		liveAhead = newFormsLiveAhead()
	}
	tick := RefsFormsTick{Cursor: after}
	owed, err := refs.ListOwedAfter(ctx, s.store.Pool, after, blockIndexItemBatch)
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
			indexed, err := s.reindexOwed(ctx, source)
			switch {
			case ctx.Err() != nil:
				return tick, ctx.Err()
			case err != nil:
				s.log().Error("dispatch: refs forms index skipped text it could not index",
					"kind", source.Kind, "id", source.ID, "error", LoggedError(err))
			case indexed:
				tick.Texts++
			}
		case "scope":
			settled, err := s.settleScope(ctx, source)
			switch {
			case ctx.Err() != nil:
				return tick, ctx.Err()
			case err != nil:
				s.log().Error("dispatch: refs forms index skipped the texts of a document whose questions changed",
					"artifact", source.ID, "error", LoggedError(err))
			case settled:
				tick.Scopes++
			}
		case "artifact":
			document, retired, err := s.latestDocumentVersion(ctx, source.ID)
			switch {
			case ctx.Err() != nil:
				return tick, ctx.Err()
			case err != nil:
				s.log().Error("dispatch: refs forms index skipped a document it could not index",
					"artifact", source.ID, "error", LoggedError(err))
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
				case errors.Is(err, errPassUnfinished):
					tick.Unfinished = true
				case errors.Is(err, ErrDocNewerContent):
					s.log().Warn("dispatch: refs forms index skipped a document holding an element this build cannot read",
						"artifact", source.ID, "error", LoggedError(err))
				case err != nil:
					s.log().Error("dispatch: refs forms index skipped a document it could not index",
						"artifact", source.ID, "error", LoggedError(err))
				default:
					drained.count(&tick)
				}
			}
		default:
			s.log().Error("dispatch: refs forms index skipped a row of a kind it does not drain",
				"kind", source.Kind, "id", source.ID)
		}
		tick.Cursor = source
	}
	liveAhead.forgetUnlisted(after, taken, tick.Full)
	if !tick.Full {
		tick.Cursor = refs.Owed{}
	}
	tick.OwedTexts, err = refs.CountOwed(ctx, s.store.Pool)
	return tick, err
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
