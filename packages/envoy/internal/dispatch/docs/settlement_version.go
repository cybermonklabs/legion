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
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

func (st *settlement) commitVersion(ctx context.Context) settleOutcome {
	s, room, state, tx, ledger := st.service, st.room, st.state, st.tx, st.ledger
	markdown, offsets, layout, err := st.markdown, st.offsets, st.layout, st.renderErr
	reused := st.versioned == st.read && !st.reconciliation.changedTree()
	s.serviceSeams.runBeforeSettleVersionRender(room, st.read, reused)
	if !reused {
		markdown, offsets, layout, err = renderTreeWithLayout(st.versioned)
	}
	var staged stagedVersion
	if err == nil {
		staged, err = s.stageVersion(ctx, room, renderedTree{
			tree: st.versioned, markdown: markdown, offsets: offsets, layout: layout, schema: ledger.schemaOf(room),
			again: func() (renderedTree, error) { return st.versionAgain(ctx) },
		}, nil)
	}
	if err != nil {
		if len(st.slots) == 0 && skipUnreadableSettlement(s.logger, room, err) {
			return settleOutcome{}
		}
		return st.abandon(err)
	}
	st.staged = staged

	if st.roomRefusedUpdate() {
		return st.endOnRefusedUpdate()
	}
	state.mu.Lock()
	if s.stopping.Load() || state.failed != nil || (st.overtakenLocked() && len(st.slots) == 0) {
		s.unlockState(room, state)
		s.discardSuppressedPersistence(room, st.slots...)
		return settleOutcome{}
	}
	s.unlockState(room, state)

	if err := st.limit.writes(); err != nil {
		return st.abandon(err)
	}
	versioning, err := st.queueVersion(ctx)
	if err != nil {
		if len(st.slots) == 0 && errors.Is(err, ErrDocNewerContent) && skipUnreadableSettlement(s.logger, room, err) {
			return settleOutcome{}
		}
		return st.abandon(err)
	}
	if err := ledger.writes.Send(ctx); err != nil {
		return st.abandon(err)
	}
	st.published = ledger.events
	committed := authorCapture{state: state}
	if versioning {
		committed = st.credit.capture
	}
	advanced, err := s.commitSettlement(ctx, tx, ledger, room, committed, func(err error) {
		if err != nil {
			return
		}
		st.credit.consumeAskAuthorsLocked(st.reconciliation.indexedAskBlocks)
		state.settleNext = time.Time{}
		if !st.overtakenLocked() {
			state.settleFailures = 0
		}
	})
	st.noteHold()
	if err != nil {
		return st.commitFailed(advanced, fmt.Errorf("commit document settlement: %w", err))
	}
	st.finishSlots()
	st.letClose()
	s.events.PublishAt(ledger.committedAt, st.published...)
	st.reconciliation.logWritten(s, room)
	for _, copy := range st.reconciliation.owedCopies {
		s.scheduleSettle(copy)
	}
	if !st.issueClosed {
		s.sweepUnrecordedMarks(room, st.versioned)
	}
	if !st.gone && !st.isAwaited() {
		st.letRebuildClose()
		st.storeReading()
	}
	return settleOutcome{}
}

func (st *settlement) versionAgain(ctx context.Context) (renderedTree, error) {
	if err := st.readVersion(ctx, true); err != nil {
		return renderedTree{}, err
	}
	markdown, offsets, layout, err := renderTreeWithLayout(st.versioned)
	return renderedTree{tree: st.versioned, markdown: markdown, offsets: offsets, layout: layout, schema: st.ledger.schemaOf(st.room)}, err
}

func (st *settlement) storeReading() {
	s, rendered := st.service, st.staged.rendered
	ctx, stop := context.WithCancel(st.parent)
	defer stop()
	defer context.AfterFunc(s.serving, stop)()
	warn := func(message string, err error) {
		if s.serving.Err() == nil {
			s.log().Warn(message, "room", st.room, "error", err)
		}
	}
	var stands bool
	if err := s.store.Pool.QueryRow(ctx, readingStandsStatement, st.room, st.generationRead, st.snapshotCursor).Scan(&stands); err != nil {
		warn("dispatch: a settlement cannot tell whether the document's reading is stored, so the document's next edit may read the whole text", err)
		return
	}
	if stands || s.serving.Err() != nil {
		return
	}
	reading := pmdoc.ReadWhole(rendered.tree, rendered.markdown)
	if rendering := s.renderingOf(st.doc); rendering != nil && reading.Known() {
		rendering.settle(settledReading{seq: st.versionedAt, reading: reading})
	}
	record, known := rendered.layout.WithReading(reading).ReadingRecord(rendered.markdown)
	if !known {
		return
	}
	if _, err := s.store.Pool.Exec(ctx, storeLateReadingStatement, st.room, st.snapshotCursor, record.TextSHA256, record.SchemaDigest,
		record.RendererVersion, record.Elements, record.Nodes, record.Cells, st.generationRead); err != nil {
		warn("dispatch: the reading of a settled version is not stored, so the document's next edit reads the whole text", err)
	}
}

func (st *settlement) queueVersion(ctx context.Context) (bool, error) {
	s, room, tx := st.service, st.room, st.tx
	markdown, offsets := st.staged.rendered.markdown, st.staged.rendered.offsets
	st.ledger.holdCopies(room, st.reconciliation.copiedFrom)
	contentChanged, err := contentChangedSinceVersion(ctx, tx, room, st.latest.docUpdateVersion)
	if err != nil {
		return false, err
	}
	versioning := contentChanged
	if contentChanged {
		held, err := st.latest.holds(ctx, tx, room, markdown)
		if err != nil {
			return false, err
		}
		versioning = !held
	}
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
	if err := st.reconciliation.nameVersion(ctx, tx, st.owner.lock, settledVersion, st.credit.settlementActor()); err != nil {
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
			index:            indexUnlessLarge,
			keptEditor:       keptEditor,
			staged:           &st.staged,
		})
		if writeErr != nil {
			return false, writeErr
		}
		err := deleteCapturedPendingAuthors(ctx, tx, room, st.credit.capture)
		if err = s.serviceSeams.runAfterSettleVersionWrite(room, err); err != nil {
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
		if cited, reindexed, err = st.indexCitedQuestions(ctx, markdown, offsets, &result); err != nil {
			return false, err
		}
	} else if cited, reindexed, err = st.indexCitedQuestions(ctx, markdown, offsets, nil); err != nil {
		return false, err
	}
	if !versioning {
		if err := s.endWithoutVersion(ctx, tx, room, st.versioned, st.credit.versionActor(), &st.places); err != nil {
			return false, err
		}
		if err := st.carryToLatestVersion(ctx); err != nil {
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

func (st *settlement) carryToLatestVersion(ctx context.Context) error {
	if st.issueClosed || st.owner.Retired {
		return nil
	}
	if _, carried := st.ledger.PendingReview(st.room); carried {
		return nil
	}
	return st.service.carryToSavedVersion(ctx, st.tx, st.room, st.latest.Version, st.latest.stored())
}

func (st *settlement) indexCitedQuestions(ctx context.Context, markdown string, offsets []pmdoc.BlockOffset, written *versionWriteResult) ([]graphstore.Uncaused, bool, error) {
	s := st.service
	opened := mentions.QuestionsNamed(maps.Keys(st.reconciliation.opened))
	if written != nil && !written.leftBlocks || !mentions.CitesQuestion(markdown, s.origins, opened) {
		return nil, false, nil
	}
	var stated []graphstore.Uncaused
	version, left := &st.latest.Version, true
	if written != nil {
		version = &written.version
	} else {
		if st.latest.Number == 0 {
			return nil, false, nil
		}
		if held, err := st.latest.holds(ctx, st.tx, st.room, markdown); err != nil || !held {
			return nil, false, err
		}
		if err := oweDocumentIndex(ctx, st.tx, st.room, s.markingRule); err != nil {
			return nil, false, err
		}
		rendered := renderedTree{tree: st.versioned, markdown: markdown, offsets: offsets}
		index, err := s.indexDocument(ctx, st.tx, st.room, version.Number, version.CreatedAt, markdown, rendered, &st.reconciliation.sources, indexUnlessLarge)
		if err != nil {
			return nil, false, fmt.Errorf("index version %d of %s, whose text cites a question its settlement opened: %w", version.Number, st.room, err)
		}
		stated, left = append(stated, index.stated), index.left
	}
	if left {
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
