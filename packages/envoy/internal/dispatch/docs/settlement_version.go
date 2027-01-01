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
	reused := st.versioned == st.read && !st.reconciliation.changedTree()
	s.serviceSeams.runBeforeSettleVersionRender(room, st.read, reused)
	if !reused {
		markdown, offsets, err = renderTreeWithOffsets(st.versioned)
	}
	var staged stagedVersion
	if err == nil {
		staged, err = s.stageVersion(ctx, room, renderedTree{tree: st.versioned, markdown: markdown, offsets: offsets}, nil)
	}
	if errors.Is(err, ErrSchemaChangedDuringWrite) && st.repaired {
		staged, err = st.stageVersionReadAgain(ctx)
	}
	if errors.Is(err, ErrSchemaChangedDuringWrite) && !st.repaired {
		return settleDone, st.storeWithoutRepairs(ctx, st.overtaken(err))
	}
	if err != nil {
		if len(st.slots) == 0 && skipUnreadableSettlement(s.logger, room, err) {
			return settleDone, settleOutcome{}
		}
		return settleDone, st.abandon(err)
	}
	st.staged, ledger.fixed = staged, true

	if st.roomRefusedUpdate() {
		return settleDone, st.endOnRefusedUpdate()
	}
	state.mu.Lock()
	if s.stopping.Load() || state.failed != nil || (state.roomGeneration != st.generation && len(st.slots) == 0) {
		s.unlockState(room, state)
		s.discardSuppressedPersistence(room, st.slots...)
		return settleDone, settleOutcome{}
	}
	s.unlockState(room, state)

	versioning, err := st.queueVersion(ctx)
	if err != nil {
		if len(st.slots) == 0 && errors.Is(err, ErrDocNewerContent) && skipUnreadableSettlement(s.logger, room, err) {
			return settleDone, settleOutcome{}
		}
		return settleDone, st.abandon(err)
	}
	if err := ledger.writes.Send(ctx); err != nil {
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
		}
	}); err != nil {
		return settleDone, st.commitFailed(advanced, fmt.Errorf("commit document settlement: %w", err))
	}
	st.finishSlots()
	st.letClose()
	for _, event := range st.published {
		s.events.Publish(event)
	}
	st.reconciliation.logWritten(s, room)
	for _, copy := range st.reconciliation.owedCopies {
		s.scheduleSettle(copy)
	}
	if !st.issueClosed {
		s.sweepUnrecordedMarks(room, st.versioned)
	}
	return settleDone, settleOutcome{}
}

func (st *settlement) stageVersionReadAgain(ctx context.Context) (stagedVersion, error) {
	if err := st.readVersion(ctx); err != nil {
		return stagedVersion{}, err
	}
	markdown, offsets, err := renderTreeWithOffsets(st.versioned)
	if err != nil {
		return stagedVersion{}, err
	}
	return st.service.stageVersion(ctx, st.room, renderedTree{tree: st.versioned, markdown: markdown, offsets: offsets}, nil)
}

func (st *settlement) queueVersion(ctx context.Context) (bool, error) {
	s, room, tx := st.service, st.room, st.tx
	markdown, offsets := st.staged.rendered.markdown, st.staged.rendered.offsets
	contentChanged, err := contentChangedSinceVersion(ctx, tx, room, st.latest.docUpdateVersion)
	if err != nil {
		return false, err
	}
	versioning := contentChanged && !st.latest.holds(markdown)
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
	if st.issueClosed && kept == nil && st.savedNothing(versioning) {
		if err := clearSettlementPendingRow(ctx, tx, room); err != nil {
			return false, err
		}
	} else if err := clearSettlementPending(ctx, tx, room, kept); err != nil {
		return false, err
	}
	if err := st.reconciliation.nameVersion(ctx, tx, st.owner.lock, settledVersion); err != nil {
		return false, err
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
				return false, err
			}
		}
		result, writeErr := s.writeVersionTx(ctx, tx, room, st.staged.rendered, st.credit.versionActor(), &versionWrite{
			authors:          st.credit.authors,
			capture:          &st.credit.capture,
			docUpdateVersion: &st.snapshotCursor,
			settled:          &st.reconciliation.sources,
			closedIssue:      st.issueClosed,
			settlement:       true,
			places:           st.places,
			deferBlockIndex:  true,
			keptEditor:       keptEditor,
			staged:           &st.staged,
		})
		if writeErr != nil {
			return false, writeErr
		}
		if err := deleteCapturedPendingAuthors(ctx, tx, room, st.credit.capture); err != nil {
			return false, err
		}
		if err := s.settleSeams.afterVersionWrite(room); err != nil {
			return false, err
		}
		if err := s.settledEditNotice(ctx, tx, room, st.issueClosed, result.version.Number, st.credit.authors, st.credit.capture.latest); err != nil {
			return false, err
		}
		versionEvent := documentOwnerEvent(model.ArtifactVersion, st.owner, room, st.credit.versionActor(),
			ArtifactVersionEventPayload(room, st.owner.Name, result.version, nil, result.changes))
		if err := st.appendEvents(ctx, settlementEvent{event: versionEvent, facts: []*graphstore.Uncaused{&result.blocks}}); err != nil {
			return false, err
		}
		if err := st.stateCopiesAndReadability(ctx, at, graphstore.LatestEvent); err != nil {
			return false, err
		}
		if cited, reindexed, err = st.indexCitedQuestions(ctx, markdown, offsets, &result.version); err != nil {
			return false, err
		}
	} else if cited, reindexed, err = st.indexCitedQuestions(ctx, markdown, offsets, nil); err != nil {
		return false, err
	}
	if !versioning {
		if err := s.endWithoutVersion(ctx, tx, room, st.versioned, st.credit.versionActor(), &st.places); err != nil {
			return false, err
		}
	}
	if err := st.reconciliation.writeOpenedAskTies(ctx, tx, room, settledVersion, st.versioned, offsets); err != nil {
		return false, err
	}
	if reindexed {
		last := &st.reconciliation.events[len(st.reconciliation.events)-1]
		for index := range cited {
			last.causes(&cited[index])
		}
	}
	if err := st.appendEvents(ctx, st.reconciliation.events...); err != nil {
		return false, err
	}
	if reindexed {
		if err := write(ctx, tx, func(b *store.WriteBatch) error {
			refs.QueueStamp(b, "artifact", room)
			return nil
		}); err != nil {
			return false, err
		}
	}
	if !versioning {
		if err := st.stateCopiesAndReadability(ctx, at, graphstore.NoEvent); err != nil {
			return false, err
		}
	}
	return versioning, nil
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
	tree := versionTree(s.logger, room, markdown, offsets, st.versioned)
	facts, err := refs.DecisionFacts(ctx, tx, room, record, offsets, tree, blockPointers(offsets, tree), typedSources(ctx, tx, room, tree, &st.reconciliation.sources))
	if err != nil {
		return graphstore.Uncaused{}, err
	}
	located := refs.NewReader(ctx, tx, record.Writer, "artifact", room, s.origins).Mentions(markdown)
	plan, err := refs.PlanQuestionCitations(ctx, tx, index, room, record, version.Number, version.CreatedAt, now, markdown, s.origins, offsets, located, facts, asks)
	if err != nil {
		return graphstore.Uncaused{}, err
	}
	recordBlockIndex(ctx, tx, room, plan.Held())
	owe := store.OweCloseInputs(ctx, store.CloseInputs{Input: model.CloseInputDocument, Artifacts: []string{room}})
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		if err := plan.Queue(b); err != nil {
			return err
		}
		return owe(b)
	}); err != nil {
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
