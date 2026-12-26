package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (st *settlement) commitVersion(ctx context.Context) (settleStep, settleOutcome) {
	s, room, state, tx, ledger := st.service, st.room, st.state, st.tx, st.ledger
	markdown, offsets, err := st.markdown, st.offsets, st.renderErr
	reused := st.versioned == st.read && !st.reconciliation.changedTree() && st.capped == nil
	if s.beforeSettleVersionRender != nil {
		s.beforeSettleVersionRender(room, st.read, reused)
	}
	switch {
	case st.capped != nil:
		markdown, offsets, err = st.capped.Markdown, st.capped.Offsets, nil
	case st.deferred && !reused:
		markdown, offsets, err = pmdoc.RenderUnsearched(st.versioned)
	case !reused:
		markdown, offsets, err = st.rendering(ctx, st.versioned)
	}
	if errors.Is(err, errSpellBeforeLock) {
		if step, outcome := st.unspelled(); step != settleOn {
			return step, outcome
		}
		markdown, offsets, err = pmdoc.RenderUnsearched(st.versioned)
	}
	if err != nil {
		if len(st.slots) == 0 && skipUnreadableSettlement(s.logger, room, err) {
			return settleDone, settleOutcome{}
		}
		return settleDone, st.abandon(err)
	}

	if st.roomRefusedUpdate() {
		return settleDone, st.endOnRefusedUpdate()
	}
	state.mu.Lock()
	if s.stopping.Load() || state.failed != nil {
		s.unlockState(room, state)
		s.discardSuppressedPersistence(room, st.slots...)
		return settleDone, settleOutcome{}
	}
	if state.supersede != st.supersede && len(st.slots) == 0 {
		return st.supersededLocked()
	}
	s.unlockState(room, state)

	contentChanged, err := contentChangedSinceVersion(ctx, tx, room, st.latest.docUpdateVersion)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	// A settlement that deferred after its spelling repairs (repairSpellings) versions nothing: its
	// read still holds a loss the room does not, and the settlement it arms after its commit
	// versions the room once a read of it holds none.
	versioning := contentChanged && !st.latest.holds(markdown) && !st.deferred
	if versioning && st.owner.Retired {
		s.log().Warn("dispatch: settlement stores the updates of a retired document and writes no version of it",
			"room", room, "latest_version", st.latest.Number)
		versioning = false
	}
	settledVersion := st.latest.Number
	if versioning {
		settledVersion++
	}
	var kept *model.Actor
	if st.issueClosed && !st.credit.actor.SameAs(SettlementActor) {
		kept = &st.credit.actor
	}
	switch {
	case st.deferred || st.owesAfterRead:
		// The document still owes the settlement this one leaves to the next: the edits a read
		// before the lock lacks are past the position its version records (commitRepairs).
	case st.issueClosed && kept == nil && st.savedNothing(versioning):
		if err := clearSettlementPendingRow(ctx, tx, room); err != nil {
			return settleDone, st.abandon(err)
		}
	default:
		if err := clearSettlementPending(ctx, tx, room, kept); err != nil {
			return settleDone, st.abandon(err)
		}
	}
	if err := st.reconciliation.nameVersion(ctx, tx, room, st.owner, settledVersion); err != nil {
		return settleDone, st.abandon(err)
	}
	at := time.Now().UTC()
	var cited []graphstore.Uncaused
	reindexed := false
	if versioning {
		var keptEditor *model.Actor
		if st.credit.kept {
			keptEditor = &st.credit.actor
		}
		if st.reconciliation.answeredGone || st.versioned != st.reconciled {
			if err := holdRoomRemovals(ctx, tx, room, st.versioned, st.credit.authors); err != nil {
				return settleDone, st.abandon(err)
			}
		}
		result, writeErr := s.writeVersionTx(ctx, tx, room, renderedTree{tree: st.versioned, markdown: markdown, offsets: offsets}, st.credit.versionActor(), &versionWrite{
			authors:          st.credit.authors,
			capture:          &st.credit.capture,
			docUpdateVersion: &st.snapshotCursor,
			settled:          &st.reconciliation.sources,
			closedIssue:      st.issueClosed,
			settlement:       true,
			deferBlockIndex:  true,
			keptEditor:       keptEditor,
		})
		if writeErr != nil {
			if len(st.slots) == 0 && errors.Is(writeErr, ErrDocNewerContent) && skipUnreadableSettlement(s.logger, room, writeErr) {
				return settleDone, settleOutcome{}
			}
			return settleDone, st.abandon(writeErr)
		}
		if err := deleteCapturedPendingAuthors(ctx, tx, room, st.credit.capture); err != nil {
			return settleDone, st.abandon(err)
		}
		if s.afterSettleVersionWrite != nil {
			if err := s.afterSettleVersionWrite(room); err != nil {
				return settleDone, st.abandon(err)
			}
		}
		if err := s.settledEditNotice(ctx, tx, room, st.issueClosed, result.version.Number, st.credit.authors, st.credit.capture.latest); err != nil {
			return settleDone, st.abandon(err)
		}
		versionEvent := model.Event{
			IssueKey: st.owner.IssueKey,
			Type:     "artifact.version",
			Actor:    st.credit.versionActor(),
			Payload:  ArtifactVersionEventPayload(room, st.owner.Name, result.version, nil, result.changes),
		}
		if st.owner.IssueKey == nil {
			versionEvent.ArtifactID = &room
		}
		if err := st.appendEvents(ctx, []model.Event{versionEvent}, map[int][]*graphstore.Uncaused{0: {&result.blocks}}); err != nil {
			return settleDone, st.abandon(err)
		}
		if err := st.stateCopiesAndReadability(ctx, at, graphstore.LatestEvent); err != nil {
			return settleDone, st.abandon(err)
		}
		if cited, reindexed, err = st.indexCitedQuestions(ctx, markdown, offsets, &result.version); err != nil {
			return settleDone, st.abandon(err)
		}
	} else if cited, reindexed, err = st.indexCitedQuestions(ctx, markdown, offsets, nil); err != nil {
		return settleDone, st.abandon(err)
	}
	if err := st.reconciliation.writeOpenedAskTies(ctx, tx, room, settledVersion, st.versioned, offsets); err != nil {
		return settleDone, st.abandon(err)
	}
	caused, err := st.reconciliation.causedByEvent(st.reconciliation.events)
	if err != nil {
		return settleDone, st.abandon(err)
	}
	if reindexed {
		last := len(st.reconciliation.events) - 1
		if caused == nil {
			caused = map[int][]*graphstore.Uncaused{}
		}
		for index := range cited {
			caused[last] = append(caused[last], &cited[index])
		}
	}
	if err := st.appendEvents(ctx, st.reconciliation.events, caused); err != nil {
		return settleDone, st.abandon(err)
	}
	if reindexed {
		if err := write(ctx, tx, func(b *store.WriteBatch) error {
			refs.QueueStamp(b, "artifact", room)
			return nil
		}); err != nil {
			return settleDone, st.abandon(err)
		}
	}
	if !versioning {
		if err := st.stateCopiesAndReadability(ctx, at, graphstore.NoEvent); err != nil {
			return settleDone, st.abandon(err)
		}
	}
	if err := ledger.runQueue(ctx, nil); err != nil {
		return settleDone, st.abandon(err)
	}
	st.published = ledger.events
	committed := authorCapture{state: state}
	if versioning {
		committed = st.credit.capture
	}
	if advanced, err := s.commitSettlement(ctx, tx, ledger, room, committed, func(err error) {
		if err != nil {
			return
		}
		st.credit.consumeAskAuthorsLocked(st.reconciliation.indexedAskBlocks)
		if state.roomGeneration == st.generation {
			state.settleFailures = 0
			state.unsettled = len(state.inflight) > 0
			if !state.unsettled {
				state.lastActor = nil
			}
		}
	}); err != nil {
		return settleDone, st.commitFailed(advanced, fmt.Errorf("commit document settlement: %w", err))
	}
	st.finishSlots()
	st.run.logUsed(func(string) string {
		if st.owner.IssueKey == nil {
			return ""
		}
		return *st.owner.IssueKey
	})
	for _, event := range st.published {
		s.events.Publish(event)
	}
	st.reconciliation.logCopiedBlocks(s.logger, room)
	for _, loss := range st.repaired {
		logLoss(s.logger, room, pathSettlementRepair, loss)
	}
	if versioning && st.capped != nil {
		for _, loss := range st.capped.Losses {
			logLoss(s.logger, room, pathSettlement, loss)
		}
	}
	switch {
	case st.againAfterCommit:
		st.respell = true
	case st.deferred:
		s.scheduleSettle(room)
	}
	for _, copy := range st.reconciliation.owedCopies {
		s.scheduleSettle(copy)
	}
	if !st.issueClosed {
		s.sweepUnrecordedMarks(room, st.versioned)
	}
	return settleDone, settleOutcome{}
}

func (st *settlement) indexCitedQuestions(ctx context.Context, markdown string, offsets []pmdoc.BlockOffset, written *model.Version) ([]graphstore.Uncaused, bool, error) {
	s := st.service
	opened := slices.Sorted(maps.Keys(st.reconciliation.opened))
	deferred := len(offsets) > s.blockIndexBound
	if len(opened) == 0 || written != nil && !deferred || !refs.CitesQuestions(markdown, s.origins, opened) {
		return nil, false, nil
	}
	var stated []graphstore.Uncaused
	version := written
	if version == nil {
		if st.latest.Number == 0 || !st.latest.holds(markdown) {
			return nil, false, nil
		}
		version = &st.latest.Version
		if err := oweDocumentIndex(ctx, st.tx, st.room, s.markingRule); err != nil {
			return nil, false, err
		}
		rendered := renderedTree{tree: st.versioned, markdown: markdown, offsets: offsets}
		_, indexed, err := s.indexDocument(ctx, st.tx, st.room, version.Number, version.CreatedAt, markdown, rendered, &st.reconciliation.sources, true)
		if err != nil {
			return nil, false, fmt.Errorf("index version %d of %s, whose text cites a question its settlement opened: %w", version.Number, st.room, err)
		}
		stated = append(stated, indexed)
	}
	if deferred {
		links, err := st.indexCitingBlocks(ctx, *version, markdown, offsets, slices.Sorted(maps.Values(st.reconciliation.opened)))
		if err != nil {
			return nil, false, err
		}
		stated = append(stated, links)
	}
	return stated, true, nil
}

func (st *settlement) indexCitingBlocks(ctx context.Context, version model.Version, markdown string, offsets []pmdoc.BlockOffset, asks []string) (graphstore.Uncaused, error) {
	s, tx, room := st.service, st.tx, st.room
	record, err := indexedVersionOf(ctx, tx, room, version.Number)
	if err != nil {
		return graphstore.Uncaused{}, err
	}
	index, err := heldBlockIndex(ctx, tx, room)
	if err != nil {
		return graphstore.Uncaused{}, err
	}
	now, err := transactionNow(ctx, tx)
	if err != nil {
		return graphstore.Uncaused{}, err
	}
	blocks := offsetBlocks(offsets)
	tree := versionTree(s.logger, room, markdown, blocks, st.versioned)
	facts, err := refs.DecisionFacts(ctx, tx, room, record, blocks, tree, blockPointers(blocks, tree), typedSources(ctx, tx, room, tree, &st.reconciliation.sources))
	if err != nil {
		return graphstore.Uncaused{}, err
	}
	located := refs.NewReader(ctx, tx, record.Writer, "artifact", room, s.origins).Mentions(markdown)
	plan, err := refs.PlanQuestionCitations(ctx, tx, index, room, record, version.Number, version.CreatedAt, now, markdown, s.origins, blocks, located, facts, asks)
	if err != nil {
		return graphstore.Uncaused{}, err
	}
	recordBlockIndex(ctx, tx, room, plan.Held())
	if err := write(ctx, tx, plan.Queue); err != nil {
		return graphstore.Uncaused{}, fmt.Errorf("write the links of the blocks of %s citing a question its settlement opened: %w", room, err)
	}
	return plan.Stated(), nil
}

func (s *Service) settledEditNotice(ctx context.Context, tx pgx.Tx, room string, closedIssue bool, version int, authors []model.Actor, latest *model.Actor) error {
	if closedIssue {
		return writeExec(ctx, tx, "delete the closed issue's document's edit notice", dropEditNotice, room)
	}
	return s.recordEditNotice(ctx, tx, room, version, authors, latest)
}
