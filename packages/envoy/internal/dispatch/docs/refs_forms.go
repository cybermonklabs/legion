package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// RefsDrainsLease names the lease one pass of the reference drains runs under
// (RunRefsFormsReconciliation), which drains its six queues, refs_forms_owed,
// refs_decisions_forms_owed, refs_store_forms_owed, refs_result_forms_owed,
// refs_decisions_forms_seed_owed and refs_one_source_owed. A lease of its own rather than
// BlockIndexLease: a period one process has served is skipped by the others (duty.Exclusive), and
// during a rolling update the process that wins the block index's period may be one of a build
// before this one, which knows nothing of some of these queues and would drain none of them.
//
// A name of its own rather than the `refs-forms`, `refs-forms-decisions`, `refs-forms-store` or
// `refs-forms-result` the builds before this one run their forms drains under, for that same
// reason read against those builds: their loops take their lease every BlockIndexReconcileInterval
// too, and whichever of two processes ticks first inside a period serves it, so the other's tick is
// refused for as long as the phase between their timers holds - and a period such a build serves
// drains nothing of refs_one_source_owed, a queue it knows nothing of, a period of
// `refs-forms-store` or an earlier name nothing of refs_result_forms_owed either, and a period of
// `refs-forms` or `refs-forms-decisions` nothing of refs_store_forms_owed. Under a name no earlier
// build takes, this build's loop serves every period of its own, and a build before it goes on
// serving its own lease beside it: during the roll each queue is drained by a build that reads its
// rule, and a source two drains reach is indexed by whichever of them took the source's owner
// lock, which is what orders two indexers of one text whatever the lease.
const RefsDrainsLease = "refs-drains"

// RefsFormsTick is what one pass of one of the loop's drains did (ReconcileRefsForms).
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
	// OwedTexts is what the pass's own queue holds after the pass.
	OwedTexts int
	// Cursor is the row the next pass lists after (refs.ListOwedAfter): the last row this pass
	// took while its listing was full or it left documents for the next pass, and the start
	// again, the zero row, once a listing reaches the end of the queue.
	Cursor refs.Owed
	// Full reports a listed batch that was full, or documents the pass left for the next one, so
	// more may be waiting.
	Full bool
}

// oneSourceSeedState is where the seed's walk stood when a pass ran it: the kind its batch took,
// empty once the walk is done, and whether the walk has finished
// (store.RefsOneSourceSeedProgress). The one-source drain's line carries it, so a reader of the
// log sees the walk's progress beside what its queue still holds.
type oneSourceSeedState struct {
	kind string
	done bool
}

// formsDrain is one queue's walk across the loop's passes: the queue itself, the keyset cursor
// the next pass starts from, the documents its passes found live ahead, the state of the seed
// that fills the queue, and the last pass it logged. Each queue keeps its own, apart from the
// others', since a cursor is a row of one queue's order.
type formsDrain struct {
	queue  refs.OwedQueue
	cursor refs.Owed
	// liveAhead is the documents this drain's passes found live ahead, and logged the last pass
	// it wrote a line for: a pass that drained nothing and leaves the same counts (a document
	// whose live text stays ahead, left owed every pass) logs nothing.
	liveAhead formsLiveAhead
	logged    RefsFormsTick
	// seed is the state the pass before this drain's left the seed's walk in, and loggedSeed
	// the state the last line carried. It is set for the one-source queue alone, whose seed is
	// the walk (seedOneSourceTick); a migration of the release that added the forms queue and the
	// Decisions page's seeded each of those, and the store forms queue and the result forms queue
	// hold only what their relays write (migrations 20261206140100 and 20261211023100).
	seed       *oneSourceSeedState
	loggedSeed oneSourceSeedState
	// oneShot says nothing writes the queue after its migration, so a pass that finds it empty is
	// the last: done is then set, and the loop reads the queue no more.
	// kept for one release: decisions-ref-repair
	oneShot bool
	done    bool
}

func newFormsDrain(queue refs.OwedQueue) *formsDrain {
	return &formsDrain{queue: queue, liveAhead: newFormsLiveAhead()}
}

// newOneSourceDrain is the drain of the one-source queue, the one whose pass runs the seed's
// walk first (refsDrainsPass), which has not run yet.
func newOneSourceDrain() *formsDrain {
	drain := newFormsDrain(refs.RefsOneSourceOwed)
	drain.seed = &oneSourceSeedState{}
	return drain
}

// newRefsDrains is the drains of the loop, in the order a pass runs them: the forms queue, the
// live queue of the Decisions page's reading, the store forms queue, the result forms queue, the
// Decisions page's bootstrap queue, which only the seed migration writes and which the loop stops
// reading once a pass finds it empty, and the one-source queue, whose seed's walk runs before its
// pass. None has found a document live ahead yet.
func newRefsDrains() []*formsDrain {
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
		newOneSourceDrain(),
	}
}

// RunRefsFormsReconciliation drains the queues of sources an older build indexed with a rule
// before this build's, a pass of each in turn:
//
//   - refs_forms_owed (refs.RefsFormsOwed, migrations 20261117025900-20261117025910): every
//     comment, ask, issue message and document an older build indexed without the reference
//     forms this build reads - an issue's tab addresses and a document's dashboard URLs - which
//     that build's index deleted the edges of;
//   - the two queues of the reading of an issue's Decisions page (migrations
//     20261126040000-20261126040600): the live queue, refs_decisions_forms_owed
//     (refs.RefsDecisionsFormsOwed), of every source the release that added it found indexed by
//     the release before it, and settled its row of the first queue for, without that reading,
//     which that build's index deleted the edges of or wrote the retired decisions document's
//     edge beside, and the bootstrap queue, refs_decisions_forms_seed_owed
//     (refs.RefsDecisionsFormsSeedOwed), of every text already stored when the seed ran;
//   - the store forms queue, refs_store_forms_owed (refs.RefsStoreFormsOwed, migrations
//     20261206140000-20261206140100), of every source the release before indexed, and settled
//     its row of the first queue for, without the addresses of a node the store names by its own
//     id (`dispatch://lens/<uuid>` and the forms beside it), which that build's index deleted the
//     edges of;
//   - the result forms queue, refs_result_forms_owed (refs.RefsResultFormsOwed, migrations
//     20261211023000-20261211023100), of every source a build before it indexed, and settled its
//     row of the first queue for, without reading `dispatch://result/<uuid>`;
//   - refs_one_source_owed (refs.RefsOneSourceOwed, migrations
//     20261203001000-20261203001010): every source an older build indexed without the rule that
//     gives a mention one source - a bare key or a `#id` written in code is held by no index
//     where an address written there is a reference as any other is, an ask a document block
//     holds leaves its question and its options to the block, and a document reads no reference
//     in an ask opener's answer - which that build's index wrote the edges of
//     back.
//
// A row of any of them stays owed until a build that reads its rule has indexed that text itself.
//
// The Decisions page's live queue's drain indexes each document with this build's own pass at the
// version it stands at (drainFormsDocument), so it also states the typed facts of a version the
// release before that reading indexed and settled: that release accepts a decision, a reading or
// an ask's shaped in a document already holding that element, tags each block's node block,
// states none of their values or typed tuples, and deletes the rows of the decided_by and
// from_ask of every decision it re-indexes. This build's pass gives those nodes their supertags,
// values and tuples, and moves an ask's shaped to the ask's node (refs' BlockIndexing.rehome),
// whatever reading of the page the text holds.
//
// The one-source queue is seeded by the walk this loop runs before that queue's pass
// (seedOneSourceTick, store.WalkRefsOneSourceSeed). The walk owes stored text in committed
// batches. The drain works through the owed sources at its own batch size and can continue
// after the walk is done. The queue has converged when a drain line reports seed_done=true and
// owed_texts=0. The other queues need no walk: a migration seeds the forms queue and the
// Decisions page's, and the store forms queue and the result forms queue hold only what their
// relays write.
//
// A duty of its own, under its own lease (RefsDrainsLease), rather than a batch of the
// block-index pass (RunBlockIndexReconciliation), which drains refs_grammar_owed: during a
// rolling update a period the older process served there would drain nothing of these queues.
// One pass of each at start, then every blockIndexStep while any pass's batch is full or the
// walk ran a batch or gave way to a writer, and every BlockIndexReconcileInterval once none of
// these holds (a seed batch that fails for another reason waits that interval too), until ctx
// ends, as the block-index pass is paced (duty.RunLeasedAfterEachPass). A pass runs the queues
// in newRefsDrains' order, the forms queue before the queues its delete relays into (the
// Decisions page's live queue, the store forms queue and the result forms queue), so a row an
// older build relays while
// the first pass runs is listed by a pass after it. One loop under one
// lease, and no lease of its own for another queue or for the walk, so store.LeasePoolSize and
// the connections each process opens stay as they are, and one process walks the stored
// sources at a time. Each drain keeps the block index's two pieces of state across its passes:
// the keyset cursor each pass starts from, and the documents its passes found live ahead
// (formsDrain); the walk's cursor is a row of the database (migration 20261203001010). A pass
// that fails or is full never keeps the passes after it from running; only the end of ctx does.
func (s *Service) RunRefsFormsReconciliation(ctx context.Context, leases duty.Leases) {
	ctx = store.WithTransactionTracking(ctx)
	drains := newRefsDrains()
	duty.RunLeasedAfterEachPassTo(ctx, s.logger, leases, RefsDrainsLease, BlockIndexReconcileInterval, func(ctx context.Context, _ time.Duration) time.Duration {
		return s.refsDrainsPass(ctx, drains)
	})
}

// refsDrainsPass runs one pass of each drain that is not done, in order, the one-source queue's
// after the seed's next batch, each at the drain's own batch size, and returns the shortest wait
// any of them asked for: blockIndexStep when a pass reported a full batch or the walk ran a batch
// or gave way to a writer, BlockIndexReconcileInterval otherwise. The one-source queue has
// converged when its drain line reports seed_done=true and owed_texts=0. A pass that fails or is
// full never keeps the passes after it from running; only the end of ctx does.
func (s *Service) refsDrainsPass(ctx context.Context, drains []*formsDrain) time.Duration {
	wait := BlockIndexReconcileInterval
	shorter := func(next time.Duration) {
		if next < wait {
			wait = next
		}
	}
	for _, drain := range drains {
		// kept for one release: decisions-ref-repair
		if drain.done {
			continue
		}
		if drain.seed != nil {
			shorter(s.seedOneSourceTick(ctx, drain.seed))
		}
		shorter(s.refsFormsTick(ctx, drain))
		if ctx.Err() != nil {
			return BlockIndexReconcileInterval
		}
	}
	return wait
}

// seedOneSourceTick runs the next batch of the one-source queue's seed, the walk that owes the
// queue every source stored before its triggers went live whose edges this build's rule can
// change (store.WalkRefsOneSourceSeed, migration 20261203001010), records where the walk stands
// in state, which the drain's line carries, and answers how long to wait before the next pass: a
// pass that ran a batch asks for the loop's short step, so the walk goes on at that pace while
// it has sources to read.
//
// A walk already done reads only the cursor row. Before its first batch, this process captures
// other transactions in this database and skips the seed while any of them still runs
// (oneSourceSeedMayRun). The drains keep running; no leased pass waits for a transaction to end.
// A batch that gives way on a lock or statement timeout is retried after the short step.
// Other errors, and a closed gate, are retried after the reconcile interval.
func (s *Service) seedOneSourceTick(ctx context.Context, state *oneSourceSeedState) time.Duration {
	kind, done, err := store.RefsOneSourceSeedProgress(ctx, s.store.Pool)
	switch {
	case ctx.Err() != nil:
		return BlockIndexReconcileInterval
	case err != nil:
		s.log().Error("dispatch: refs one-source seed", "error", err)
		return BlockIndexReconcileInterval
	case done:
		*state = oneSourceSeedState{done: true}
		return BlockIndexReconcileInterval
	}
	ready, err := s.oneSourceSeedMayRun(ctx)
	if err != nil {
		s.log().Error("dispatch: refs one-source seed transaction gate", "error", err)
		return BlockIndexReconcileInterval
	}
	if !ready {
		*state = oneSourceSeedState{kind: kind}
		return BlockIndexReconcileInterval
	}
	done, err = store.WalkRefsOneSourceSeed(ctx, s.store.Pool, store.RefsOneSourceSeedBatch)
	switch {
	case ctx.Err() != nil:
		return BlockIndexReconcileInterval
	case err != nil:
		if store.IsRefsOneSourceSeedGiveWay(err) {
			s.log().Info("dispatch: refs one-source seed gave way to a writer", "kind", kind, "error", err)
			return blockIndexStep
		}
		s.log().Error("dispatch: refs one-source seed", "kind", kind, "error", err)
		return BlockIndexReconcileInterval
	}
	if done {
		kind = ""
	}
	*state = oneSourceSeedState{kind: kind, done: done}
	return blockIndexStep
}

// oneSourceSeedTransaction is one transaction open in this database when the gate captured its
// set, keyed by backend and start so a backend that begins another transaction leaves the set.
type oneSourceSeedTransaction struct {
	pid     int32
	started time.Time
}

// oneSourceSeedGate is the cut-over barrier the walk needs because 20261203001004 replaces
// the version hook's function rather than creating a trigger: a writer that loaded the earlier
// body before the replacement committed holds no table lock the migration waited out, so the
// walk waits for every transaction open when it first looks (oneSourceSeedMayRun).
type oneSourceSeedGate struct {
	captured    bool
	opened      bool
	members     map[oneSourceSeedTransaction]bool
	hiddenSince time.Time
	warned      bool
}

// oneSourceSeedGateWarning is how long a transaction keeps the gate closed before the log
// names it once. No age opens the gate.
const oneSourceSeedGateWarning = 3 * time.Minute

// oneSourceSeedTransactions is every other backend of this database in a transaction, with
// the database's clock. A hidden start reads as in store.textVersionsOpenWritersQuery: a client
// backend that shows no xact_start, is not idle and holds its virtual transaction id's lock.
const oneSourceSeedTransactions = `
select a.pid, a.xact_start, now()
  from pg_stat_activity a
 where a.datname = current_database() and a.pid <> pg_backend_pid()
   and (a.xact_start is not null
        or a.xact_start is null and a.state is distinct from 'idle'
           and (a.backend_type = 'client backend' or a.backend_type is null and a.usesysid is not null)
           and exists (select from pg_locks l where l.pid = a.pid and l.locktype = 'virtualxid'))`

// oneSourceSeedMayRun reports whether the walk may run its next batch. Its first complete read
// captures the transactions then open; the gate opens, for the life of the process, once none of
// them still runs. A transaction whose start this login cannot read leaves the capture undone,
// since a hidden start cannot be told from one that predates the migration. After capture, a
// hidden start cannot prove that the transaction captured for that backend has ended.
func (s *Service) oneSourceSeedMayRun(ctx context.Context) (bool, error) {
	gate := &s.oneSourceSeedGate
	if gate.opened {
		return true, nil
	}
	rows, err := s.store.Pool.Query(ctx, oneSourceSeedTransactions)
	if err != nil {
		return false, fmt.Errorf("read the transactions before the one-source seed: %w", err)
	}
	defer rows.Close()
	if !gate.captured {
		clear(gate.members)
	} else {
		for transaction := range gate.members {
			gate.members[transaction] = false
		}
	}
	var observed time.Time
	var hidden int32
	for rows.Next() {
		var pid int32
		var started pgtype.Timestamptz
		if err := rows.Scan(&pid, &started, &observed); err != nil {
			return false, fmt.Errorf("read a transaction before the one-source seed: %w", err)
		}
		if !started.Valid {
			hidden = pid
			for transaction := range gate.members {
				if transaction.pid == pid {
					gate.members[transaction] = true
				}
			}
			continue
		}
		transaction := oneSourceSeedTransaction{pid: pid, started: started.Time.UTC()}
		if _, captured := gate.members[transaction]; !gate.captured || captured {
			if gate.members == nil {
				gate.members = make(map[oneSourceSeedTransaction]bool)
			}
			gate.members[transaction] = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("read the transactions before the one-source seed: %w", err)
	}
	if !gate.captured && hidden != 0 {
		if gate.hiddenSince.IsZero() {
			gate.hiddenSince = observed
		}
		if !gate.warned && observed.Sub(gate.hiddenSince) >= oneSourceSeedGateWarning {
			s.log().Warn("dispatch: refs one-source seed waits for a transaction whose start is hidden",
				"pid", hidden, "xact_start", "not visible")
			gate.warned = true
		}
		return false, nil
	}
	gate.captured = true
	var oldest oneSourceSeedTransaction
	for transaction, present := range gate.members {
		if !present {
			delete(gate.members, transaction)
			continue
		}
		if oldest.pid == 0 || transaction.started.Before(oldest.started) {
			oldest = transaction
		}
	}
	if oldest.pid == 0 {
		gate.opened, gate.members = true, nil
		return true, nil
	}
	if !gate.warned && observed.Sub(oldest.started) >= oneSourceSeedGateWarning {
		s.log().Warn("dispatch: refs one-source seed waits for an older transaction",
			"pid", oldest.pid, "xact_start", oldest.started)
		gate.warned = true
	}
	return false, nil
}

// refsFormsTick runs one pass from the drain's cursor. On success it advances the cursor and
// logs counts if it drained anything or the counts or seed state changed since the last log; a
// one-shot drain whose pass left its queue empty is done, and logs that once. On error it logs
// the failure, leaves the cursor and last logged state as they were, and returns the reconcile
// interval. It returns blockIndexStep when the pass left more waiting (RefsFormsTick.Full).
func (s *Service) refsFormsTick(ctx context.Context, drain *formsDrain) time.Duration {
	name := drain.queue.Name()
	tick, err := s.ReconcileRefsForms(ctx, drain.queue, drain.cursor, drain.liveAhead)
	if ctx.Err() != nil {
		return BlockIndexReconcileInterval
	}
	if err != nil {
		s.log().Error("dispatch: "+name+" reconciliation", "queue", drain.queue.Table(), "error", err)
		return BlockIndexReconcileInterval
	}
	if tick.Texts > 0 || tick.Documents > 0 || tick.Gone > 0 || tick.LiveAhead != drain.logged.LiveAhead ||
		tick.Unindexed != drain.logged.Unindexed || tick.OwedTexts != drain.logged.OwedTexts ||
		(drain.seed != nil && *drain.seed != drain.loggedSeed) {
		line := []any{"queue", drain.queue.Table(), "texts", tick.Texts, "documents", tick.Documents, "gone", tick.Gone,
			"live_ahead", tick.LiveAhead, "unindexed", tick.Unindexed, "owed_texts", tick.OwedTexts}
		if drain.seed != nil {
			line = append(line, "seed_kind", drain.seed.kind, "seed_done", drain.seed.done)
			drain.loggedSeed = *drain.seed
		}
		s.log().Info("dispatch: "+name+" index", line...)
		drain.logged = tick
	}
	drain.cursor = tick.Cursor
	// kept for one release: decisions-ref-repair
	if drain.oneShot && tick.OwedTexts == 0 && !tick.Full {
		drain.done = true
		s.log().Info("dispatch: "+name+" index found its bootstrap queue empty, which only its migration writes, and reads it no more",
			"queue", drain.queue.Table())
	}
	if tick.Full {
		return blockIndexStep
	}
	return BlockIndexReconcileInterval
}

// ReconcileRefsForms runs one pass over queue, one of the six this loop drains: it lists at most
// blockIndexItemBatch rows of that queue past after, in the queue's order, oldest first
// (refs.ListOwedAfter), and drains each in a transaction of its own. A comment, an ask or an
// issue message goes through refs.ReindexOwed, which re-indexes its text with this build's rule
// and settles its row in the same transaction. A document is indexed here, at its latest
// version, by the block index's own writer (drainFormsDocument), at most
// blockIndexDocumentBatch of them a pass, the bound the block index reads documents under; the
// pass ends at the first document past that bound, and the next pass, which comes after
// blockIndexStep, starts there. Every statement of the pass names the queue it was given, and
// each index settles every queue's row for the source it indexed (refs.replaceRefs), so a pass
// of one queue leaves the others nothing to do for a source it drained.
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
	// A caller outside the loop can pass a zero memo, as the block index's can pass none: a
	// throwaway one costs no more than reading again the documents this one pass finds live ahead.
	if liveAhead.documents == nil {
		liveAhead = newFormsLiveAhead()
	}
	name := queue.Name()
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
				s.log().Error("dispatch: "+name+" index skipped text it could not index",
					"kind", source.Kind, "id", source.ID, "error", LoggedError(err))
			case indexed:
				tick.Texts++
			}
		case "artifact":
			document, retired, err := s.latestDocumentVersion(ctx, source.ID)
			switch {
			case ctx.Err() != nil:
				return tick, ctx.Err()
			case err != nil:
				s.log().Error("dispatch: "+name+" index skipped a document it could not index",
					"artifact", source.ID, "error", LoggedError(err))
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
					s.log().Warn("dispatch: "+name+" index skipped a document holding an element this build cannot read",
						"artifact", source.ID, "error", LoggedError(err))
				case err != nil:
					s.log().Error("dispatch: "+name+" index skipped a document it could not index",
						"artifact", source.ID, "error", LoggedError(err))
				default:
					drained.count(&tick)
				}
			}
		default:
			s.log().Error("dispatch: "+name+" index skipped a row of a kind it does not drain",
				"kind", source.Kind, "id", source.ID)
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

// drainFormsDocument drains one `artifact` row of the pass's own queue (source.Queue, one of
// refs.RefsFormsOwed, refs.RefsDecisionsFormsOwed, refs.RefsStoreFormsOwed,
// refs.RefsResultFormsOwed, refs.RefsDecisionsFormsSeedOwed and refs.RefsOneSourceOwed), source, by
// indexing the document itself, at document's latest version (latestDocumentVersion), through the
// index the block index writes a document with (indexOwedDocument, indexRenderedVersion): its own
// mentions, the mentions its blocks hold and the excerpt each shows, read with this build's rule
// and recorded by the record rule (refs.RecordExcerpts).
//
// The row is settled by this drain only through its own index of the document, in that index's
// transaction (indexOwedDocument's settle, which clears the document's row of each queue it is
// in), and only while it holds the enqueued_at it was listed with. It is not settled by owing
// the document a block index, as refs_grammar_owed's drain settles its own (drainOwedDocument):
// any build's block-index pass may take a document owed one, and a build that predates this
// build's rule would index it with the rule it knows and leave nothing owed. So the document is
// owed a block index here (oweDocumentIndex), which indexOwedDocument requires of what it
// indexes, and indexed in the same pass. Whoever indexes it between the two leaves
// indexOwedDocument finding it no longer owed: an older build's block index leaves the row owed
// until this build's own index of the document commits, in a later pass, and a process of this
// build settles the row with its own index (refs.replaceRefs), which settles every queue's row
// for the document. A document whose live text is ahead of its latest version is left owed as
// the block index leaves it, for the settlement that writes its next version, and remembered in
// liveAhead as the block index remembers one; a version an older build writes then owes the row
// again through the forms hook (20261117025904) and the installed grammar function extended by
// 20261203001004, and through the relays of 20261126040100, 20261206140100 and 20261211023100 once
// that build settles it. A version this build writes indexes the document and settles it.
//
// A document that is gone, or holds no markdown version, owes no text and is owed no block index:
// its row is settled while it holds the enqueued_at it was listed with. An older build's removal
// of a document deletes its edges, which owes the forms queue the document (migration
// 20261117025906), and its settle of that queue relays the row into the Decisions page's live
// queue, the store forms queue and the result forms queue only while the document's own row
// stands (migrations 20261126040100, 20261206140100 and 20261211023100), so a removal leaves at
// worst a row this settles as gone.
//
// So is a retired document (retired, artifact_retirements, read by latestDocumentVersion), counted
// as gone, whatever its read would be, in whichever queue its row stands, and
// whatever liveAhead remembers of it (ReconcileRefsForms reads the retirement before the memo): the
// block index's owed-document pass leaves a retired document out and writes nothing for it
// (owedDocuments, indexOwedDocument), so it is neither owed a block index here (oweDocumentIndex)
// nor indexed, and its row is settled with no index (refs.SettleOwed). The window pass windows a
// retired document that holds block rows or an indexed version, from its latest version, and
// settles the window marker of one with neither, writing nothing else for it (windowDocument).
// The settle of a refs_forms_owed row relays it into refs_decisions_forms_owed,
// refs_store_forms_owed and refs_result_forms_owed, and the passes over those queues, which the
// duty runs after this one in the same tick (refsFormsTick), settle the relayed rows here again,
// and relay nothing. A retirement that commits after latestDocumentVersion's read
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

// latestDocumentVersionRead is latestDocumentVersion's read of document $1: the number of its
// latest version that holds document text (versions.IsDocument), 0 where it holds none, and its
// pending settlement's marked_at.
var latestDocumentVersionRead = `
		select coalesce((select max(v.number) from artifact_versions v
		                 where v.artifact_id = $1::uuid and ` + versions.IsDocument("v") + `), 0),
		       (select p.marked_at from doc_settlements_pending p where p.artifact_id = $1::uuid),
		       exists (select 1 from artifact_retirements r where r.artifact_id = $1::uuid)
	`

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
	if err := s.store.Pool.QueryRow(ctx, latestDocumentVersionRead, artifactID).Scan(&document.version, &markedAt, &retired); err != nil {
		return owedDocument{}, false, fmt.Errorf("read the latest version of %s: %w", artifactID, err)
	}
	if markedAt != nil {
		document.markedAt = *markedAt
	}
	return document, retired, nil
}
