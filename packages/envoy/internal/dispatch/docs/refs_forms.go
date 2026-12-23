package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// RefsFormsLease names the lease one pass of the forms duty runs under
// (RunRefsFormsReconciliation). The duty drains five queues: refs_forms_owed,
// refs_decisions_forms_owed, refs_store_forms_owed, refs_result_forms_owed and
// refs_decisions_forms_seed_owed. No earlier build takes this lease. The release before runs its
// forms duty under refs-forms-store and drains every queue but refs_result_forms_owed. Older
// builds can run under refs-forms-decisions or refs-forms and leave more of these queues owed.
// Each settles refs_forms_owed, and the relays of that settle write work only this build finishes.
// Under a shared lease, a period a process of an earlier build served would skip this build's
// pass (duty.Exclusive). Beside such a process, in a roll forward or back, the queues it does not
// drain would then wait. A previous build can also hold the block index lease without draining
// these queues.
const RefsFormsLease = "refs-forms-result"

// RefsFormsTick is what one pass of the forms drain did (ReconcileRefsForms).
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

// RunRefsFormsReconciliation drains refs_forms_owed (refs.RefsFormsOwed, migrations
// 20261117025900-20261117025910): every comment, ask, issue message and document an older build
// indexed without the reference forms this build reads - an issue's tab addresses and a
// document's dashboard URLs - which that build's index deleted the edges of; the two queues of
// the reading of an issue's Decisions page (migrations 20261126040000-20261126040600): the live
// queue, refs_decisions_forms_owed (refs.RefsDecisionsFormsOwed), of every source the release
// before this one indexed, and settled its row of the first queue for, without that reading, which
// that build's index deleted the edges of or wrote the retired decisions document's edge beside,
// and the bootstrap queue, refs_decisions_forms_seed_owed (refs.RefsDecisionsFormsSeedOwed), of
// every text already stored when the seed ran; the store forms queue, refs_store_forms_owed
// (refs.RefsStoreFormsOwed, migrations 20261206140000-20261206140100), of every source an older build
// indexed and settled without the addresses of a node the store names by its own id
// (`dispatch://lens/<uuid>` and the forms beside it); and the result forms queue,
// refs_result_forms_owed (refs.RefsResultFormsOwed, migrations 20261211023000-20261211023100), of
// every source the release before indexed and settled without reading `dispatch://result/<uuid>`.
// A row stays owed until a build that reads those forms has indexed that text itself.
//
// The live queue's drain indexes each document with this build's own pass at the version it
// stands at (drainFormsDocument), so it also states the typed facts of a version the release
// before indexed and settled: that release accepts a decision, a reading or an ask's shaped in a
// document already holding that element, tags each block's node block, states none of their values
// or typed tuples, and deletes the rows of the decided_by and from_ask of every decision it
// re-indexes. This build's pass gives those nodes their supertags, values and tuples, and moves an
// ask's shaped to the ask's node (refs' BlockIndexing.rehome), whatever reading of the page the
// text holds.
//
// A duty of its own, under its own lease (RefsFormsLease), rather than a batch of the block-index
// pass (RunBlockIndexReconciliation), which drains refs_grammar_owed: during a rolling update a
// period the older process served there would drain nothing of these queues. One tick at start,
// then every interval until ctx ends. A zero interval uses blockIndexStep while a batch of any
// queue is full and BlockIndexReconcileInterval once none is, as the block-index pass is paced
// (duty.RunLeasedAfterEachPass). A tick is one pass of each queue, the forms queue first and the
// bootstrap queue last, so a row the older release relays while the first pass runs is listed by
// the passes after it. Each queue keeps the block index's two pieces of state across its passes:
// the keyset cursor each pass starts from, and the documents its passes found live ahead
// (formsLiveAhead), apart from the others', since a cursor is a row of one queue's order. The
// passes run on the one connection of the lease pool the loop reserves ("refs forms",
// cmd/dispatch's job table), whichever of them was full or failed.
func (s *Service) RunRefsFormsReconciliation(ctx context.Context, leases duty.Leases, interval time.Duration) {
	drains := newFormsDrains()
	runReconcileAfterEachPass(ctx, s.logger, leases, RefsFormsLease, BlockIndexReconcileInterval, interval, func(ctx context.Context) time.Duration {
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

// ReconcileRefsForms runs one pass over queue, refs.RefsFormsOwed, refs.RefsDecisionsFormsOwed,
// refs.RefsStoreFormsOwed, refs.RefsResultFormsOwed or refs.RefsDecisionsFormsSeedOwed: it lists at
// most blockIndexItemBatch rows of it past after, in the queue's order, oldest first
// (refs.ListOwedAfter), and drains each in a transaction of its own. A comment, an ask or an issue
// message goes through refs.ReindexOwed, which re-indexes its text with this build's grammar and
// settles its row of the queue in the same transaction, and with it the source's row of each other queue it is in. A
// document is indexed here, at its latest version, by the block index's own writer
// (drainFormsDocument), at most blockIndexDocumentBatch of them a pass, the bound the block index
// reads documents under; the pass ends at the first document past that bound, and the next pass
// starts there. With a zero interval, RunRefsFormsReconciliation waits blockIndexStep after a
// full batch; a nonzero interval, which only a test sets (the server's
// DISPATCH_TEST_LEASE_INTERVAL), replaces that wait.
//
// The rows are listed by keyset, as the block index lists its documents, so a row this drain
// leaves owed never holds back the rows past it: a document whose live text is ahead, one holding
// an element this build does not know (ErrDocNewerContent), a row that fails for a reason of its
// own, each logged and left owed. The pass's Cursor moves past every row it takes, drained or
// not, and goes back to the start once a listing is not full, so the next walk of the queue
// reads each such row again, once. liveAhead is the documents the calling loop's earlier passes
// over this queue found live ahead, which this pass counts again without reading or owing them
// an index while their version and their settlement's mark stand as found and they are not
// retired, and keeps up to date. The pass reads the retirement before the memo, so a retired
// document an earlier pass remembered live ahead goes to drainFormsDocument, which settles its row
// as gone and forgets it.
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
