package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/poolguard"
)

// RefsFormsLease names the lease one pass of the forms duty runs under
// (RunRefsFormsReconciliation). The duty drains seven queues: refs_forms_owed,
// refs_decisions_forms_owed, refs_store_forms_owed, refs_result_forms_owed,
// refs_one_source_owed, refs_decisions_forms_seed_owed and refs_one_source_seed_owed. No earlier
// build takes this lease. The release before runs its forms duty under refs-forms-result and
// drains every queue but the two of the one source rule. Older builds can run under
// refs-forms-store, refs-forms-decisions or refs-forms and leave more of these queues owed. Each
// settles refs_forms_owed, and the relays of that settle write work only this build finishes.
// Under a shared lease, a period a process of an earlier build served would skip this build's
// pass (duty.Exclusive). Beside such a process, in a roll forward or back, the queues it does not
// drain would then wait. A previous build can also hold the block index lease without draining
// these queues.
const RefsFormsLease = "refs-forms-one-source"

// RefsFormsTick is what one pass of the forms drain did (ReconcileRefsForms).
type RefsFormsTick struct {
	// Texts is how many owed comments, asks and issue messages it re-indexed, and Documents how
	// many owed documents it indexed itself, each row settled in the transaction that indexed it.
	Texts     int
	Documents int
	// Gone is how many rows it settled for a document that is gone, holds no markdown version or
	// is retired, which owes no text.
	Gone int
	// LiveAhead is how many owed documents it left owed because their live text is ahead of
	// their latest version and differs from it (indexOwedDocument), those an earlier pass found
	// so and that are still as it found them included, and Unindexed how many it left owed
	// because its own index did not run: another process indexed the document first, or a write
	// moved the document's latest version or the row's enqueued_at meanwhile.
	LiveAhead int
	Unindexed int
	// OwedTexts is what the pass's queue holds after the pass.
	OwedTexts int
	// Cursor is the row the next pass lists after (refs.ListOwedAfter): the last row this pass
	// took while its listing was full or it left documents for the next pass, and the start
	// again, the zero row, once a listing reaches the end of the queue.
	Cursor refs.Owed
	// Full reports a listed batch that was full, or documents the pass left for the next one, so
	// more may be waiting.
	Full bool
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
// (`dispatch://lens/<uuid>` and the forms beside it); the result forms queue,
// refs_result_forms_owed (refs.RefsResultFormsOwed, migrations 20261211023000-20261211023100), of
// every source an older build indexed and settled without reading `dispatch://result/<uuid>`; and
// the two queues of the rule that gives each mention one source (migrations
// 20261219031705-20261219031707): the live queue, refs_one_source_owed (refs.RefsOneSourceOwed),
// of every source the release before this one indexed and settled reading a mention inside an ask
// block under the ask as well as the document, a mention in an old ask opener's answer under the
// document, or a key or a `#id` written bare in code as an edge, and the bootstrap queue,
// refs_one_source_seed_owed (refs.RefsOneSourceSeedOwed), of every text stored before the release
// whose edges that rule can change, which this duty seeds itself in batches by primary key
// (seedOneSource) and drains with the live queue on one time budget a tick (oneSourceTickBudget).
// A row stays owed until a build that reads those forms, and that rule, has indexed that text
// itself.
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
// then every blockIndexStep while a batch of any queue is full and every
// BlockIndexReconcileInterval once none is, until ctx ends, as the block-index pass is paced
// (duty.RunLeasedAfterEachPass). A tick is one pass of each queue, the forms queue first and the
// bootstrap queues last, so a row the older release relays while the first pass runs is listed by
// the passes after it. Each queue keeps the block index's two pieces of state across its passes:
// the keyset cursor each pass starts from, and the documents its passes found live ahead
// (formsLiveAhead), apart from the others', since a cursor is a row of one queue's order. The
// passes run on the one connection of the lease pool the loop reserves ("refs forms",
// cmd/dispatch's main), whichever of them was full or failed.
func (s *Service) RunRefsFormsReconciliation(ctx context.Context, leases duty.Leases) {
	ctx = poolguard.WithTransactionTracking(ctx)
	drains := newFormsDrains()
	duty.RunLeasedAfterEachPassTo(ctx, s.logger, leases, RefsFormsLease, BlockIndexReconcileInterval, func(ctx context.Context, _ time.Duration) time.Duration {
		return s.refsFormsTick(ctx, drains)
	})
}

// formsDrain is one queue's state across the passes of the forms duty: the queue, the cursor its
// next pass lists after, the documents its passes found live ahead, and the last pass it logged.
type formsDrain struct {
	queue     refs.OwedQueue
	cursor    refs.Owed
	liveAhead formsLiveAhead
	// logged is the last pass this drain logged: a pass that drained nothing and leaves the same
	// counts (a document whose live text stays ahead, left owed every pass) logs nothing.
	logged RefsFormsTick
	// oneShot says nothing writes the queue but its seed, so a pass that finds it empty once the
	// seed is finished is the last: done is then set, and the tick reads the queue no more.
	// kept for one release: decisions-ref-repair
	// kept for one release: one-source-ref-repair
	oneShot bool
	done    bool
	// share is the time the tick's one source work may spend, on clock, seeding and indexing,
	// which every drain that holds it draws on (tickShare), nil for a pass bounded by its batches
	// alone; seeder is the seed the pass runs before it drains its queue, nil for a queue a
	// migration or a relay fills (oneSourceSeeder).
	// kept for one release: one-source-ref-repair
	share  *tickShare
	clock  clock.Clock
	seeder *oneSourceSeeder
}

// tickShare is the time one tick may spend on the drains that hold it: per, which each tick
// starts from (refsFormsTick), and left, what the passes of this tick have not spent yet. The
// one source rule's live queue and its bootstrap queue, the seed included, hold one between them
// (newFormsDrains), so their work in a tick is per and the overshoot of the one row or batch
// that crosses it, however the work falls between them.
// kept for one release: one-source-ref-repair
type tickShare struct {
	per, left time.Duration
}

func newFormsDrain(queue refs.OwedQueue) *formsDrain {
	return &formsDrain{queue: queue, liveAhead: newFormsLiveAhead(), clock: clock.Real()}
}

// newFormsDrains is the drains of the forms duty, in the order a tick runs them: the forms queue,
// the live queue of the Decisions page's reading, the store forms queue, the result forms queue,
// the live queue of the one source rule, and the two bootstrap queues, the Decisions page's, which
// only its seed migration writes, and the one source rule's, which the duty seeds itself
// (oneSourceSeeder); the duty stops reading each once a pass finds it empty after its seed. The one
// source rule's two queues share one budget a tick, oneSourceTickBudget (tickShare).
func newFormsDrains() []*formsDrain {
	// kept for one release: decisions-ref-repair
	seed := newFormsDrain(refs.RefsDecisionsFormsSeedOwed)
	seed.oneShot = true
	// kept for one release: one-source-ref-repair
	share := &tickShare{per: oneSourceTickBudget, left: oneSourceTickBudget}
	oneSource := newFormsDrain(refs.RefsOneSourceOwed)
	oneSource.share = share
	oneSourceSeed := newFormsDrain(refs.RefsOneSourceSeedOwed)
	oneSourceSeed.oneShot = true
	oneSourceSeed.share = share
	oneSourceSeed.seeder = newOneSourceSeeder()
	return []*formsDrain{
		newFormsDrain(refs.RefsFormsOwed),
		// kept for one release: decisions-ref-repair
		newFormsDrain(refs.RefsDecisionsFormsOwed),
		// kept for one release: store-forms-ref-repair
		newFormsDrain(refs.RefsStoreFormsOwed),
		// kept for one release: result-forms-ref-repair
		newFormsDrain(refs.RefsResultFormsOwed),
		// kept for one release: one-source-ref-repair
		oneSource,
		// kept for one release: decisions-ref-repair
		seed,
		// kept for one release: one-source-ref-repair
		oneSourceSeed,
	}
}

// refsFormsTick runs one pass of each drain that is not done, in order, and returns how long to
// wait before the next tick: blockIndexStep when any pass reported a full batch,
// BlockIndexReconcileInterval otherwise. A pass that fails or is full never keeps the passes after
// it from running; only the end of ctx does. Each tick starts every drain's share of time afresh
// (tickShare).
func (s *Service) refsFormsTick(ctx context.Context, drains []*formsDrain) time.Duration {
	// kept for one release: one-source-ref-repair
	for _, drain := range drains {
		if drain.share != nil {
			drain.share.left = drain.share.per
		}
	}
	wait := BlockIndexReconcileInterval
	for _, drain := range drains {
		// kept for one release: decisions-ref-repair
		// kept for one release: one-source-ref-repair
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

// formsDrainPass runs one pass of drain from its cursor, logs what it did unless it drained
// nothing and left the counts drain.logged holds, moves the drain's cursor, and reports whether
// the pass left more waiting (RefsFormsTick.Full). A drain holding a share of the tick's time
// (tickShare) spends what is left of it and no more, and a pass that finds none left reads
// nothing and reports more waiting, so the next tick, after blockIndexStep, comes to it. A drain
// with a seed that is not finished runs it first, within that budget (seedOneSource), and drains
// its queue with what the seed left of it, or leaves it for the next pass. A one-shot drain whose
// seed is finished and whose pass ran without an error and left its queue empty is done, and logs
// that once.
func (s *Service) formsDrainPass(ctx context.Context, drain *formsDrain) bool {
	var budget, spent time.Duration
	// kept for one release: one-source-ref-repair
	if share := drain.share; share != nil {
		if share.left <= 0 {
			return true
		}
		budget = share.left
		defer func() { share.left -= spent }()
	}
	if drain.seeder != nil && !drain.seeder.done {
		seeded, err := s.seedOneSource(ctx, drain.seeder, budget)
		spent += seeded
		switch {
		case ctx.Err() != nil:
			return false
		case err != nil:
			s.log().Error("dispatch: refs forms seed", "queue", drain.queue.Table(), "error", err)
			return false
		case !drain.seeder.done:
			return true
		case budget > 0 && seeded >= budget:
			return true
		case budget > 0:
			budget -= seeded
		}
	}
	draining := drain.clock.Now()
	tick, err := s.reconcileRefsForms(ctx, drain.queue, drain.cursor, drain.liveAhead, budget, drain.clock)
	spent += drain.clock.Now().Sub(draining)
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
	// kept for one release: one-source-ref-repair
	if drain.oneShot && err == nil && tick.OwedTexts == 0 && !tick.Full && (drain.seeder == nil || drain.seeder.done) {
		drain.done = true
		s.log().Info("dispatch: refs forms index found its bootstrap queue empty, which only its seed writes, and reads it no more",
			"queue", drain.queue.Table())
	}
	return tick.Full
}

// ReconcileRefsForms runs one pass over queue, refs.RefsFormsOwed, refs.RefsDecisionsFormsOwed,
// refs.RefsStoreFormsOwed, refs.RefsResultFormsOwed, refs.RefsOneSourceOwed,
// refs.RefsDecisionsFormsSeedOwed or refs.RefsOneSourceSeedOwed: it lists at
// most blockIndexItemBatch rows of it past after, in the queue's order, oldest first
// (refs.ListOwedAfter), and drains each in a transaction of its own. A comment, an ask or an issue
// message goes through refs.ReindexOwed, which re-indexes its text with this build's grammar and
// settles its row of the queue in the same transaction, and with it the source's row of each other queue it is in. A
// document is indexed here, at its latest version, by the block index's own writer
// (drainFormsDocument), at most blockIndexDocumentBatch of them a pass, the bound the block index
// reads documents under; the pass ends at the first document past that bound, and the next pass,
// which comes after blockIndexStep, starts there.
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
	return s.reconcileRefsForms(ctx, queue, after, liveAhead, 0, nil)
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
// tickShare). The pass ends after the row that crossed it, so a pass takes at least one row and a
// row is never cut.
// kept for one release: one-source-ref-repair
func (s *Service) reconcileRefsForms(ctx context.Context, queue refs.OwedQueue, after refs.Owed, liveAhead formsLiveAhead, budget time.Duration, clk clock.Clock) (RefsFormsTick, error) {
	// A caller outside the loop can pass a zero memo, as the block index's can pass none: a
	// throwaway one costs no more than reading again the documents this one pass finds live ahead.
	if liveAhead.documents == nil {
		liveAhead = newFormsLiveAhead()
	}
	if clk == nil {
		clk = clock.Real()
	}
	started := clk.Now()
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
				// This document and the rows after it wait for the next pass, which starts here.
				taken, tick.Full = owed[:index], true
				break rows
			default:
				documents++
				drained, err := s.drainFormsDocument(ctx, source, document, retired, liveAhead)
				switch {
				case ctx.Err() != nil:
					return tick, ctx.Err()
				case errors.Is(err, ErrDocNewerContent):
					// Another build wrote an element this build does not know, during a release;
					// a build that reads it indexes the document, which stays owed until then.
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
		return tick, err
	}
	return tick, nil
}

// formsLiveAhead is the forms drain's memo of the owed documents its passes found live ahead
// (indexOwedDocument), kept as the block index keeps its own (liveAheadDocuments) and for its
// reasons. documents holds each such document as it was listed then, which stillLiveAhead reads as
// the block index reads its memo: a document listed again with its version and its pending
// settlement's marked_at unchanged still holds the stored live text a pass found ahead, so it is
// counted live ahead without being read, locked or owed a block index. rows is the queue row each
// was listed under, which says where in the queue's order forgetUnlisted looks for it.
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

// forgetUnlisted drops each document whose row sorts past after, up to the last of taken while the
// pass was full, that taken does not hold: its row is settled, or a write owed it again under a
// later enqueued_at, which moved its version or its settlement's mark too, so the walk reads it
// afresh where it now sorts.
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
	// formsDocumentGone: the document is gone, holds no markdown version or is retired, and its
	// row was settled.
	formsDocumentGone
	// formsDocumentLiveAhead: the document's live text is ahead of its latest version, and its
	// row is left owed.
	formsDocumentLiveAhead
	// formsDocumentUnindexed: this drain's index did not run, and the row is left owed.
	formsDocumentUnindexed
)

// count adds what one document's drain did to tick.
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

// drainFormsDocument drains one `artifact` row of a forms queue (refs_forms_owed,
// refs_decisions_forms_owed, refs_store_forms_owed, refs_result_forms_owed, refs_one_source_owed,
// refs_decisions_forms_seed_owed or refs_one_source_seed_owed), source, by indexing the document
// itself, at document's latest
// version (latestDocumentVersion), through the index the block index writes a document with
// (indexOwedDocument, indexRenderedVersion): its own mentions, the mentions its blocks hold and the
// excerpt each shows, read with this build's grammar and recorded by the record rule (refs.RecordExcerpts).
//
// The row is settled by this drain only through its own index of the document, in that index's
// transaction (indexOwedDocument's settle, which clears the document's row of each queue it is
// in), and only while it holds the enqueued_at it was listed with. It is not settled by owing the
// document a block index, as refs_grammar_owed's drain settles its own (drainOwedDocument): any
// build's block-index pass may take a document owed one, and a build that predates these forms would
// index it without them and leave nothing owed. So the document is owed a block index here
// (oweDocumentIndex), which indexOwedDocument requires of what it indexes, and indexed in the
// same pass. Whoever indexes it between the two leaves indexOwedDocument finding it no longer
// owed: an older build's block index leaves the row owed until this build's own index of the
// document commits, in a later pass, and a process of this build settles the row with its own
// index (refs.replaceRefs). A document whose live text is ahead of its latest version is left
// owed as the block index leaves it, for the settlement that writes its next version, and
// remembered in liveAhead as the block index remembers one; a version an older build writes then
// owes the row again (migration 20261117025904, and the relays of migrations 20261126040100,
// 20261206140100, 20261211023100 and 20261219031706 once that build settles it), and one this
// build writes indexes
// the document and settles it.
//
// A document that is gone, or holds no markdown version, owes no text and is owed no block index:
// its row is settled while it holds the enqueued_at it was listed with. An older build's removal
// of a document deletes its edges, which owes the first queue the document (migration
// 20261117025906), and its settle of that queue relays the row into the live Decisions, store
// forms, result forms and one source queues only while the document's own row stands, so a
// removal leaves at worst a row this settles as gone.
//
// So is a retired document (retired, artifact_retirements, read by latestDocumentVersion), counted
// as gone, whatever its read would be, in whichever of the seven queues its row stands, and
// whatever liveAhead remembers of it (ReconcileRefsForms reads the retirement before the memo): the
// block index's owed-document pass leaves a retired document out and writes nothing for it
// (owedDocuments, indexOwedDocument), so it is neither owed a block index here (oweDocumentIndex)
// nor indexed, and its row is settled with no index (refs.SettleOwed). The window pass windows a
// retired document that holds block rows or an indexed version, from its latest version, and
// settles the window marker of one with neither, writing nothing else for it (windowDocument).
// The settle of a refs_forms_owed row relays it into refs_decisions_forms_owed,
// refs_store_forms_owed, refs_result_forms_owed and refs_one_source_owed, and the passes over
// those queues, which the duty runs after this one in the same tick (refsFormsTick), settle the
// relayed rows here again, and relay nothing. A retirement that commits after latestDocumentVersion's read
// goes on to indexOwedDocument, whose check under the owner's lock writes nothing, so the row stays
// owed for a later pass, which reads the retirement and settles it here; the debt
// oweDocumentIndex marked on the document's row then stays, and no reader of the block index's
// backlog counts it.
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

// latestDocumentVersion is document artifactID as indexOwedDocument takes it and the block index
// lists it (owedDocuments): its latest markdown version, 0 for a document that holds none or is
// gone, which has no text to index, and its pending settlement's marked_at, zero when it owes
// none; and whether it is retired (artifact_retirements, one probe of its primary key), which
// drainFormsDocument settles with no index. indexOwedDocument reads that version again under the
// document's owner row, so a version written after this read leaves the document unindexed and
// its row owed, and reads the retirement there too (artifactOwner.Retired).
func (s *Service) latestDocumentVersion(ctx context.Context, artifactID string) (document owedDocument, retired bool, err error) {
	document = owedDocument{id: artifactID}
	var markedAt *time.Time
	if err := s.store.Pool.QueryRow(ctx, `
		select coalesce((select max(v.number) from artifact_versions v
		                 where v.artifact_id = $1::uuid and v.markdown is not null), 0),
		       (select p.marked_at from doc_settlements_pending p where p.artifact_id = $1::uuid),
		       exists (select 1 from artifact_retirements r where r.artifact_id = $1::uuid)
	`, artifactID).Scan(&document.version, &markedAt, &retired); err != nil {
		return owedDocument{}, false, fmt.Errorf("read the latest version of %s: %w", artifactID, err)
	}
	if markedAt != nil {
		document.markedAt = *markedAt
	}
	return document, retired, nil
}
