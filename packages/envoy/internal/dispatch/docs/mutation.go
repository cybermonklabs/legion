package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type versionWrite struct {
	named            bool
	summary          *string
	authors          []model.Actor
	capture          *authorCapture
	docUpdateVersion *int64
	settled          *askBlockSources
	closedIssue      bool
	settlement       bool
	deferBlockIndex  bool
	keptEditor       *model.Actor
	// kept for one release: decisions-step
	steps decisionStepCases
}

func mergeInto[K comparable, V any](dst *map[K]V, src map[K]V) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[K]V, len(src))
	}
	maps.Copy(*dst, src)
}

func recoverMutation(logger *slog.Logger, room string, err *error, panicked *bool) {
	if recovered := recover(); recovered != nil {
		*panicked = true
		*err = fmt.Errorf("document mutation panicked: %v\n%s", recovered, debug.Stack())
		logTo(logger).Error("dispatch: document mutation panicked", "room", room, "error", *err)
	}
}

type capRebuildKind uint8

const (
	capRebuildNone capRebuildKind = iota
	capRebuildUpload
	capRebuildEdit
)

type liveOperation struct {
	tx         pgx.Tx
	write      *liveWrite
	fork       *crdt.Doc
	read       forkReadMark
	updates    [][]byte
	recorded   bool
	panicked   bool
	capRebuild capRebuildKind
	// kept for one release: decisions-step
	decisionsStep bool
	logger        *slog.Logger
}

func (s *Service) openLiveOperation(ctx context.Context, artifactID string) (liveOperation, error) {
	if s.shuttingDown(artifactID) {
		return liveOperation{}, ErrServiceUnavailable
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return liveOperation{}, errUnjoined
	}
	ledger := ledgerFrom(ctx)
	write, err := s.joinLiveWrite(ctx, ledger, artifactID)
	if err != nil {
		return liveOperation{}, err
	}
	fork, err := s.forkLive(ctx, write)
	if err != nil {
		return liveOperation{}, err
	}
	return liveOperation{tx: tx, write: write, fork: fork, read: write.forkRead, logger: s.logger}, nil
}

func (op *liveOperation) abandon() {
	if !op.panicked && (op.recorded || len(op.updates) == 0) {
		return
	}
	op.write.releaseFork()
	op.write.addedAskBlockIDs, op.write.renamedAskBlockIDs, op.write.carriedAskAuthors = nil, nil, nil
}

func (op *liveOperation) change(mutate func() error) (*marginWatch, error) {
	unsubscribe := op.fork.OnUpdate(func(update []byte, _ any) {
		op.updates = append(op.updates, append([]byte(nil), update...))
	})
	margin, stopMargin := watchMargin(op.fork)
	err := func() (err error) {
		defer recoverMutation(op.logger, op.write.artifactID, &err, &op.panicked)
		return mutate()
	}()
	stopMargin()
	unsubscribe()
	return margin, err
}

func (s *Service) recordLiveOperation(ctx context.Context, op *liveOperation, actor model.Actor, rendered renderedTree, contentChanged bool, rendering publishedRendering) error {
	var update []byte
	var version persistence.Version
	if refusal := refuseUndecodable(op.fork); refusal != nil {
		// kept for one release: decisions-step
		if op.capRebuild == capRebuildNone && !op.decisionsStep {
			return refusal
		}
		var err error
		if update, version, err = s.rebuildUpload(ctx, op, rendered.tree); err != nil {
			return err
		}
	} else {
		var err error
		if update, err = mergeUpdates(op.updates); err != nil {
			return err
		}
		if err := ledgerFrom(ctx).flushThrough(ctx, op.tx, op.write.artifactID, op.write.point); err != nil {
			return fmt.Errorf("store the room's updates ahead of a live document write: %w", err)
		}
		if version, err = s.persistence.AppendUpdateTx(ctx, op.tx, op.write.artifactID, update, contentChanged); err != nil {
			return fmt.Errorf("append transactional live document update: %w", err)
		}
	}
	if len(op.write.versions) == 0 {
		s.hooks.parkLiveWrite(s.logger, op.write.artifactID, PauseAfterFirstAppend)
	}
	if err := op.write.state.failure(); err != nil {
		s.log().Warn("dispatch: refuse a joined write on a failed document room",
			"room", op.write.artifactID, "error", LoggedError(err))
		return err
	}
	op.write.tree, op.write.markdown, op.write.offsets = rendered.tree, rendered.markdown, rendered.offsets
	if _, err := s.writeVersionTx(ctx, op.tx, op.write.artifactID, rendered, actor, nil); err != nil {
		return fmt.Errorf("refresh transactional document anchors: %w", err)
	}
	op.write.anchorsTree = rendered.tree
	op.write.updates = append(op.write.updates, update)
	op.write.versions = append(op.write.versions, version)
	op.write.renderings = append(op.write.renderings, rendering)
	op.recorded = true
	return nil
}

func (s *Service) applyLive(ctx context.Context, artifactID string, actor model.Actor, mutate func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error) error {
	return s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{}, mutate)
}

type liveWriteOptions struct {
	rendered   *renderedTree
	capRebuild capRebuildKind
	// kept for one release: decisions-step
	decisionsStep bool
	refuse        *batchWrite
	stored        func(fellBack bool, rendered renderedTree) error
}

func (s *Service) applyLiveOperation(ctx context.Context, artifactID string, actor model.Actor, opts liveWriteOptions, mutate func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error) error {
	op, err := s.openLiveOperation(ctx, artifactID)
	if err != nil {
		return err
	}
	defer op.abandon()
	op.capRebuild = opts.capRebuild
	// kept for one release: decisions-step
	op.decisionsStep = opts.decisionsStep
	fork, write := op.fork, op.write
	before, startErr := s.readForkTree(fork)
	if startErr != nil && !errors.Is(startErr, ErrDocOutsideSchema) {
		return startErr
	}
	if write.readTree == nil && startErr == nil && len(write.updates) == 0 {
		write.readTree = before.Node()
	}
	var beforeMarkdown string
	var beforeKnown bool
	var knownPath *atomic.Uint64
	if startErr == nil {
		switch {
		case write.forkMarkdown != nil:
			beforeMarkdown, beforeKnown, knownPath = *write.forkMarkdown, true, &s.renderPaths.beforeFromRoom
		case write.tree != nil:
			beforeMarkdown, beforeKnown, knownPath = write.markdown, true, &s.renderPaths.beforeFromWrite
		}
	}
	write.forkMarkdown = nil
	repaired := false
	if startErr == nil && !write.emailLinksChecked {
		rendering := func() string {
			if !beforeKnown {
				if markdown, err := documentMarkdownValid(before); err == nil {
					beforeMarkdown, beforeKnown, knownPath = markdown, true, &s.renderPaths.beforeRendered
				}
			}
			return beforeMarkdown
		}
		if repaired, err = s.repairOwedBeforeMutate(ctx, &op, before.Node(), rendering); err != nil {
			return err
		}
		write.emailLinksChecked = true
		if repaired {
			before, startErr = s.readForkTree(fork)
			if startErr != nil && !errors.Is(startErr, ErrDocOutsideSchema) {
				return startErr
			}
			beforeKnown = false
		}
	}
	repairUpdates := len(op.updates)
	rendered := startErr != nil
	start := func() error {
		if !rendered {
			if beforeKnown {
				knownPath.Add(1)
			} else {
				beforeMarkdown, startErr = documentMarkdownValid(before)
				s.renderPaths.beforeRendered.Add(1)
			}
			rendered = true
		}
		return startErr
	}
	margin, mutateErr := op.change(func() error {
		return mutate(fork, before, func(inner func(*crdt.Transaction)) { fork.Transact(inner) })
	})
	if mutateErr != nil {
		return joinedSchemaError(s.qualifyPlacementRetries(ctx, op.tx, artifactID, before.Node(), opts.refuse, actor, func() (string, error) {
			err := start()
			return beforeMarkdown, err
		}, func() (*crdt.Doc, error) { return fork, nil }, mutateErr), start)
	}
	if len(op.updates) == 0 {
		return websocket.ErrNoChanges
	}
	mutated := len(op.updates) > repairUpdates
	wroteNothing := !mutated && startErr == nil
	tree := before
	if !wroteNothing {
		tree, err = s.readForkTree(fork)
	}
	var markdown string
	var offsets []pmdoc.BlockOffset
	var layout *pmdoc.Layout
	if err == nil {
		markdown, offsets, layout, err = writtenRendering(opts.rendered, op.read.warm(), tree)
	}
	if err == nil && wroteNothing {
		beforeMarkdown, rendered = markdown, true
		s.renderPaths.beforeRendered.Add(1)
	}
	fellBack := false
	if err == nil && mutated && writesTextHoldingAt(before.Node(), tree.Node()) {
		if fellBack, err = op.repairEmailLinks(tree.Node(), markdown); err != nil {
			return err
		}
		if fellBack {
			if tree, err = s.readForkTree(fork); err == nil {
				markdown, offsets, layout, err = writtenRendering(opts.rendered, op.read.warm(), tree)
			}
		}
	}
	if err != nil {
		return joinedSchemaError(err, start)
	}
	if opts.stored != nil {
		if err := opts.stored(fellBack, renderedTree{tree: tree.Node(), markdown: markdown, offsets: offsets}); err != nil {
			return err
		}
	}
	contentChanged, weighedFrom := true, (*pmdoc.Node)(nil)
	err = start()
	if err != nil && !errors.Is(err, ErrDocOutsideSchema) {
		return err
	}
	unchanged := beforeMarkdown == markdown
	if unchanged {
		markdown = beforeMarkdown
	}
	if err == nil {
		contentChanged, weighedFrom = !unchanged, before.Node()
	}
	appendedChange := contentChanged || repaired
	var added map[string]struct{}
	if contentChanged {
		added = addedAskBlockIDs(before.Node(), tree.Node())
	}
	excused, err := s.refuseWrittenTree(ctx, op.tx, artifactID, growth{before: beforeMarkdown, after: markdown, unchanged: unchanged, margin: margin, anchors: anchorWatch{before: weighedFrom, after: tree.Node()}, serverState: func() bool {
		return weighedFrom != nil && tree.Node().EqualOutsideServerState(weighedFrom)
	}}, renderedTree{tree: tree.Node(), markdown: markdown, offsets: offsets}, opts.refuse)
	if err != nil {
		return err
	}
	if mutated {
		var dropErr error
		if before.Node() == nil {
			dropErr = forgetLiveRepairLinks(ctx, op.tx, artifactID)
		} else if changed := changedTextblockIDs(before.Node(), tree.Node()); len(changed) > 0 {
			dropErr = dropLiveRepairLinks(ctx, op.tx, artifactID, changed)
		}
		if dropErr != nil {
			return dropErr
		}
	}
	before, weighedFrom = pmdoc.ValidDocument{}, nil
	var rendering publishedRendering
	if op.read.warm() {
		rendering = publishedRendering{forkReadMark: op.read, rendered: layoutRenderingWith(markdown, offsets, layout), forkVector: fork.StateVector()}
	}
	if err := s.recordLiveOperation(ctx, &op, actor, renderedTree{tree: tree.Node(), markdown: markdown, offsets: offsets}, appendedChange, rendering); err != nil {
		return err
	}
	s.logExcusedBlocks(artifactID, excused)
	if contentChanged && !isLifecycleWrite(ctx) {
		s.creditLiveWrite(op.write, actor)
		maps.DeleteFunc(added, func(id string, _ struct{}) bool {
			_, excluded := op.write.renamedAskBlockIDs[id]
			return excluded
		})
		mergeInto(&op.write.addedAskBlockIDs, added)
	}
	return nil
}

func (s *Service) refuseWrittenTree(ctx context.Context, tx pgx.Tx, artifactID string, g growth, written renderedTree, judge *batchWrite) ([]pmdoc.StoredMisread, error) {
	if err := refuseGrowth(g); err != nil {
		return nil, err
	}
	prior := g.anchors.before
	var excused []pmdoc.StoredMisread
	if judge != nil && !g.unchanged {
		var err error
		excused, err = judge.judgeStored(prior != nil, g.before, written.tree, written.markdown)
		if err != nil {
			return nil, err
		}
	}
	checks := checkBlockNodes(written.tree)
	introduced := introducedCIChecks(checks, prior)
	if err := refuseCICheckText(introduced); err != nil {
		return nil, err
	}
	if err := refuseCheckBranches(checks, prior); err != nil {
		return nil, err
	}
	if err := refuseBlockPointers(ctx, tx, artifactID, written.tree, prior, written.offsets); err != nil {
		return nil, err
	}
	if err := refuseCICheckBlocks(ctx, tx, artifactID, introduced); err != nil {
		return nil, err
	}
	if err := refuseReadingsWithoutAnswers(ctx, tx, artifactID, written.tree, prior); err != nil {
		return nil, err
	}
	return excused, nil
}

func (s *Service) qualifyPlacementRetries(ctx context.Context, tx pgx.Tx, artifactID string, before *pmdoc.Node, write *batchWrite, actor model.Actor, previous func() (string, error), fork func() (*crdt.Doc, error), err error) error {
	var refusal *ErrInsertDoesNotFit
	if !errors.As(err, &refusal) {
		return err
	}
	if refusal.tried && (before == nil || pmdoc.BlockIDRepairCount(before) > 0) {
		unkept := &ErrUnkeptBlockIDs{}
		refusal.aheadRetry, refusal.outsideRetry = nil, nil
		refusal.AheadRefused, refusal.OutsideRefused = unkept, unkept
		return err
	}
	var beforeMarkdown string
	var outside error
	prior := before
	rendered := false
	for _, candidate := range []struct {
		retry **placementRetry
		cause *error
	}{
		{retry: &refusal.aheadRetry, cause: &refusal.AheadRefused},
		{retry: &refusal.outsideRetry, cause: &refusal.OutsideRefused},
	} {
		retry := *candidate.retry
		*candidate.retry = nil
		if retry == nil {
			continue
		}
		qualify := func() error {
			var precondition *model.EditPrecondition
			if write != nil {
				precondition = write.precondition
			}
			if hasTableAnchorMutation(retry.ops) {
				_, checkErr := runBatch(newBatchTree(retry.batch.beforeTree), retry.ops, func(current *batchTree, operation model.EditOp) error {
					if precondition == nil {
						return s.validateTableEditAnchors(ctx, artifactID, current, operation)
					}
					_, _, checkErr := s.prevalidateTableEditAnchor(ctx, artifactID, current, operation)
					return checkErr
				}, retry.batch.before, nil)
				if checkErr != nil {
					return checkErr
				}
			}
			if precondition != nil {
				if _, checkErr := checkEditPrecondition(before, *precondition); checkErr != nil {
					return checkErr
				}
				if _, checkErr := requirePreconditionCoverage(newBatchTree(retry.batch.beforeTree), retry.ops, *precondition, retry.batch.before); checkErr != nil {
					return checkErr
				}
			}
			if dropped := droppedAskBlocks(retry.batch.beforeTree, retry.batch.tree); len(dropped) > 0 {
				if checkErr := s.refuseBatchDroppedAskBlocks(ctx, artifactID, dropped, retry.batch.tree, dropperOf(ctx, actor), false); checkErr != nil {
					return checkErr
				}
			}
			if !rendered {
				var renderErr error
				beforeMarkdown, renderErr = previous()
				if errors.Is(renderErr, ErrDocOutsideSchema) {
					beforeMarkdown, prior, outside = "", nil, renderErr
				} else if renderErr != nil {
					return renderErr
				}
				rendered = true
			}
			markdown, offsets, renderErr := documentMarkdownValidWithOffsets(retry.valid)
			if renderErr != nil {
				return joinedSchemaError(renderErr, func() error { return outside })
			}
			judge := batchWrite{ops: retry.ops, batch: retry.batch, valid: retry.valid}
			if _, checkErr := s.refuseWrittenTree(ctx, tx, artifactID, growth{
				before: beforeMarkdown, after: markdown, unchanged: beforeMarkdown == markdown,
				anchors:     anchorWatch{before: prior},
				serverState: func() bool { return prior != nil && retry.valid.Node().EqualOutsideServerState(prior) },
			}, renderedTree{tree: retry.valid.Node(), markdown: markdown, offsets: offsets}, &judge); checkErr != nil {
				return checkErr
			}
			live, forkErr := fork()
			if forkErr != nil {
				return forkErr
			}
			return refuseUnwritableRetry(live, retry.valid, retry.batch.beforeTree)
		}
		if checkErr := qualify(); checkErr != nil {
			var invalidAsk *ErrInvalidAskBlock
			var invalidPrecondition *ErrInvalidPrecondition
			var failedPrecondition *ErrPreconditionFailed
			var answeredAsk *ErrAnsweredAskKept
			if !isEditRefusal(checkErr) && !errors.Is(checkErr, pmdoc.ErrBlockPointer) && !errors.Is(checkErr, ErrDocSchema) &&
				!errors.As(checkErr, &invalidAsk) && !errors.As(checkErr, &invalidPrecondition) &&
				!errors.As(checkErr, &failedPrecondition) && !errors.As(checkErr, &answeredAsk) {
				return checkErr
			}
			*candidate.cause = checkErr
		}
	}
	return err
}

func refuseUnwritableRetry(fork *crdt.Doc, valid pmdoc.ValidDocument, held *pmdoc.Node) error {
	if fork == nil {
		return errors.New("a placement retry has no live document to write over")
	}
	copied := fork.Clone(documentCopyOptions(maxUpdateItems)...)
	fragment := copied.GetXmlFragment(fragmentName)
	return copied.TransactE(func(transaction *crdt.Transaction) error {
		return pmdoc.UpdateDocument(transaction, fragment, valid, held)
	})
}

type ErrUnkeptBlockIDs struct{}

func (e *ErrUnkeptBlockIDs) Error() string {
	return "the document holds a block with no id, or an id two blocks share, so no anchor can be named until the document keeps those ids; a read of the document after that shows the ids to anchor on"
}

func (s *Service) repairOwedBeforeMutate(ctx context.Context, op *liveOperation, before *pmdoc.Node, rendering func() string) (bool, error) {
	if !pmdoc.TextHoldsAt(before) {
		return false, nil
	}
	if !knownSettlementOwed(ctx) {
		owed, err := s.settlementOwed(ctx, op.write.artifactID, op.write.state)
		if err != nil || !owed {
			return false, err
		}
	}
	return op.repairEmailLinks(before, rendering())
}

func (op *liveOperation) repairEmailLinks(tree *pmdoc.Node, rendering string) (bool, error) {
	wrote := len(op.updates)
	_, err := op.change(func() error {
		fallen, changed, err := fallBackEmailLinks(tree, rendering)
		if err != nil || !changed {
			return err
		}
		fragment := op.fork.GetXmlFragment(fragmentName)
		return op.fork.TransactE(func(txn *crdt.Transaction) error {
			return pmdoc.UpdateHolding(txn, fragment, fallen, tree)
		})
	})
	return len(op.updates) > wrote, err
}

func writesTextHoldingAt(before, after *pmdoc.Node) bool {
	if before == nil {
		return pmdoc.TextHoldsAt(after)
	}
	return changesTextHoldingAt(before, after)
}

func (s *Service) settlementOwed(ctx context.Context, room string, state *roomState) (bool, error) {
	if state != nil {
		if s.owesSettlementOn(state) {
			return true, nil
		}
	} else if s.owesSettlement(room) {
		return true, nil
	}
	return settlementPending(ctx, s.queryFrom(ctx), room)
}

func (s *Service) owesSettlementOn(state *roomState) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	return s.owesSettlementLocked(state)
}

func (s *Service) owesSettlement(room string) bool {
	state := s.lockExistingState(room)
	if state == nil {
		return false
	}
	owes := s.owesSettlementLocked(state)
	s.unlockState(room, state)
	return owes
}

func (s *Service) owesSettlementLocked(state *roomState) bool {
	return state.settleDeferred || state.settling > 0 || state.pendingLocked() || state.appendingLocked() ||
		s.isSettleTimerArmed(state.settle)
}

const excusedBlocksLogged = 8

func (s *Service) logExcusedBlocks(room string, excused []pmdoc.StoredMisread) {
	limit := min(len(excused), excusedBlocksLogged)
	if len(excused) > excusedBlocksLogged {
		limit--
	}
	for _, block := range excused[:limit] {
		s.log().Warn("dispatch: the stored-text check excused a block that already read back otherwise before the write",
			"room", room, "block", block.Block, "difference", block.Kind)
	}
	if len(excused) > excusedBlocksLogged {
		s.log().Warn("dispatch: the stored-text check excused more blocks that already read back otherwise than it logs",
			"room", room, "excused", len(excused), "logged", limit)
	}
}

func writtenRendering(written *renderedTree, warm bool, tree pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	if written != nil && written.tree != nil && (written.layout != nil || !warm) &&
		written.tree.EqualWithBlockIDs(tree.Node()) {
		return written.markdown, written.offsets, written.layout, nil
	}
	if warm {
		return documentRenderingValidWithLayout(tree)
	}
	markdown, offsets, err := documentMarkdownValidWithOffsets(tree)
	return markdown, offsets, nil, err
}

func (s *Service) applyMargin(ctx context.Context, artifactID string, actor model.Actor, markID string, record map[string]any) error {
	op, err := s.openLiveOperation(ctx, artifactID)
	if err != nil {
		return err
	}
	defer op.abandon()
	rendered, reused := s.reuseRendering(op.write, op.fork, "margin")
	var outsideSchema error
	if !reused {
		valid, readErr := s.readForkTree(op.fork)
		if readErr == nil {
			rendered.tree = valid.Node()
			rendered.markdown, rendered.offsets, readErr = documentMarkdownValidWithOffsets(valid)
		}
		if readErr != nil {
			if !errors.Is(readErr, ErrDocOutsideSchema) {
				return readErr
			}
			outsideSchema = readErr
		}
	}
	margin, err := op.change(func() error {
		marks := op.fork.GetMap(marksMapName)
		op.fork.Transact(func(txn *crdt.Transaction) {
			marks.Set(txn, markID, record)
		})
		return nil
	})
	if err != nil {
		return err
	}
	if outsideSchema != nil {
		return outsideSchema
	}
	if err := margin.refusal(); err != nil {
		return err
	}
	return s.recordLiveOperation(ctx, &op, actor, rendered, false, publishedRendering{})
}

func joinedSchemaError(err error, start func() error) error {
	var invalidAsk *ErrInvalidAskBlock
	if !errors.Is(err, ErrDocSchema) || errors.As(err, &invalidAsk) {
		return err
	}
	if startErr := start(); errors.Is(startErr, ErrDocOutsideSchema) {
		return startErr
	}
	return producedSchemaError(err)
}

type pointerCallerKey struct{}

func WithPointerCaller(ctx context.Context, caller model.Actor) context.Context {
	return context.WithValue(ctx, pointerCallerKey{}, caller)
}

func refuseBlockPointers(ctx context.Context, tx pgx.Tx, artifactID string, tree, prior *pmdoc.Node, offsets []pmdoc.BlockOffset) error {
	if err := pmdoc.CheckBlockPointers(tree, prior, func(pointers []pmdoc.BlockPointer) (pmdoc.BlockWriting, map[string]pmdoc.BlockTarget, error) {
		address, err := addressOfDocument(ctx, tx, artifactID)
		if err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
		caller, _ := ctx.Value(pointerCallerKey{}).(model.Actor)
		return refs.BlockTargets(ctx, tx, artifactID, address, offsetBlocks(offsets), pointers, caller)
	}); err != nil {
		return err
	}
	return pmdoc.CheckIssueTies(tree, prior, func() (string, error) {
		address, err := addressOfDocument(ctx, tx, artifactID)
		if err != nil {
			return "", err
		}
		return address.IssueKey, nil
	})
}

func addressOfDocument(ctx context.Context, tx pgx.Tx, artifactID string) (refs.DocumentAddress, error) {
	if address, pending := pendingArtifact(ctx, artifactID); pending {
		return address, nil
	}
	var address refs.DocumentAddress
	var issueKey *string
	if err := tx.QueryRow(ctx, `
		select coalesce(ref_key, ''), issue_key, coalesce(project_key, ''), coalesce(session_id, '')
		from artifacts where id = $1
	`, artifactID).Scan(&address.RefKey, &issueKey, &address.Project, &address.Session); err != nil {
		return refs.DocumentAddress{}, fmt.Errorf("read the address of document %s: %w", artifactID, err)
	}
	if issueKey != nil {
		address.IssueKey = *issueKey
	}
	return address, nil
}

func mergeUpdates(updates [][]byte) ([]byte, error) {
	switch len(updates) {
	case 0:
		return nil, websocket.ErrNoChanges
	case 1:
		return updates[0], nil
	default:
		update, err := crdt.MergeUpdatesV1(updates...)
		if err != nil {
			return nil, fmt.Errorf("merge live document updates: %w", err)
		}
		return update, nil
	}
}

func SeedRendering(markdown string) (string, error) {
	seeded, _, err := seedRendering(markdown)
	return seeded.markdown, err
}

func seedRendering(markdown string) (renderedTree, pmdoc.WrittenReadBack, error) {
	tree, read, err := parseWrittenReplacing(nil, markdown)
	if err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, err
	}
	if err := validateWrittenAskBlocks(tree); err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, &ErrInvalidAskBlock{Reason: err}
	}
	canonical, offsets, err := renderTreeWithOffsets(tree)
	if err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, err
	}
	if err := weighRendering("", canonical); err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, err
	}
	checks := checkBlockNodes(tree)
	if err := refuseCICheckText(introducedCIChecks(checks, nil)); err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, err
	}
	if err := refuseCheckBranches(checks, nil); err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, err
	}
	return renderedTree{tree: tree, markdown: canonical, offsets: offsets}, read, nil
}

func ReplacementRendering(markdown string) (string, error) {
	parsed, _, err := pmdoc.ParseWrittenAsReplacement(markdown)
	tree, err := writtenInput(markdown, parsed, err)
	if err != nil {
		return "", err
	}
	return renderTree(tree)
}

func (s *Service) SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (Stored, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return Stored{}, errUnjoined
	}
	seeded, read, err := seedRendering(markdown)
	if err != nil {
		return Stored{}, err
	}
	if err := refuseBlockPointers(ctx, tx, artifactID, seeded.tree, nil, seeded.offsets); err != nil {
		return Stored{}, err
	}
	if err := refuseCICheckBlocks(ctx, tx, artifactID, introducedCIChecks(checkBlockNodes(seeded.tree), nil)); err != nil {
		return Stored{}, err
	}
	if err := refuseReadingsWithoutAnswers(ctx, tx, artifactID, seeded.tree, nil); err != nil {
		return Stored{}, err
	}
	update, err := encodeDocumentTree(seeded.tree)
	if err != nil {
		return Stored{}, fmt.Errorf("seed live document tree: %w", err)
	}
	owes := !isVersionedSeed(ctx) || seedOwesSettlement(seeded.tree)
	appendCtx := ctx
	if !owes {
		appendCtx = withUnowedAppend(ctx)
	}
	if _, err := s.persistence.AppendUpdateTx(appendCtx, tx, artifactID, update, true); err != nil {
		return Stored{}, fmt.Errorf("seed live document: %w", err)
	}
	ledgerFrom(ctx).seeded(artifactID, seeded, actor, owes)
	ledgerFrom(ctx).wroteReadBack(artifactID, read)
	ledgerFrom(ctx).wroteWholeText(artifactID, seeded.markdown, seeded.tree, false)
	return Stored{Markdown: seeded.markdown, Tree: seeded.tree}, nil
}

type textRefusalError struct{ error }

func (e *textRefusalError) Unwrap() error { return e.error }

// locks; a replacement that names none is taken unchecked (see below). It also names the count of
// deletes the caller made the replacement at, and a replacement made at another count than the
// document's is refused (withCallerContent, forkLive). A replacement whose live
func (s *Service) ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (Stored, error) {
	ctx = withCallerContent(ctx, s.safeDeleteHooks, precondition)
	tx, joined := txFromContext(ctx)
	if !joined {
		return Stored{}, errUnjoined
	}
	anchors, err := s.openAnchoredMarks(ctx, tx, artifactID)
	if err != nil {
		return Stored{}, err
	}
	by := dropperOf(ctx, actor)
	var canonical string
	var read pmdoc.WrittenReadBack
	var unchanged bool
	var written renderedTree
	var repaired bool
	var roomRead *pmdoc.Node
	err = s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{rendered: &written, capRebuild: capRebuildUpload}, func(doc *crdt.Doc, start pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
		fragment := doc.GetXmlFragment(fragmentName)
		valid, err := startTree(start, doc)
		current := valid.Node()
		var currentMarkdown string
		if err == nil {
			currentMarkdown, err = documentMarkdownValid(valid)
		}
		repairing := errors.Is(err, ErrDocOutsideSchema)
		repaired = repairing
		if err != nil && !repairing {
			return err
		}
		if repairing {
			current = nil
		}
		if repairing {
			if precondition.ChecksContent() {
				return ErrPreconditionUnavailable
			}
		} else if precondition.ChecksContent() {
			if _, err := checkEditPrecondition(current, *precondition); err != nil {
				return err
			}
		}
		var target *pmdoc.Node
		target, read, err = parseWrittenReplacing(current, markdown)
		if err != nil {
			return &textRefusalError{err}
		}
		if repairing {
			if err := validateWrittenAskBlocks(target); err != nil {
				return &ErrInvalidAskBlock{Reason: err}
			}
			if err := s.refuseDroppedAskBlocks(ctx, artifactID, target, by); err != nil {
				return err
			}
		} else {
			if err := refuseChangedAsks(current, target, readWrittenAskBlockStrictly, newAskMarkdown()); err != nil {
				return &ErrInvalidAskBlock{Reason: err}
			}
			if dropped := droppedAskBlocks(current, target); len(dropped) > 0 {
				if err := answerDroppedAnsweredAsks(ctx, s.queryFrom(ctx), artifactID, target, droppedBlock(dropped), by, false); err != nil {
					return err
				}
			}
			roomRead = current
		}
		var offsets []pmdoc.BlockOffset
		var layout *pmdoc.Layout
		if canonical, offsets, layout, err = renderTreeWithLayout(target); err != nil {
			return &textRefusalError{err}
		}
		written = renderedTree{tree: target, markdown: canonical, offsets: offsets, layout: layout}
		if !repairing && currentMarkdown == canonical {
			unchanged = true
			return nil
		}
		type reanchor struct {
			mark   anchoredMark
			range_ pmdoc.Range
			attrs  pmdoc.MarkAttrs
		}
		reanchors := make([]reanchor, 0, len(anchors))
		if !repairing {
			keys := make([]pmdoc.MarkRef, len(anchors))
			for index, mark := range anchors {
				keys[index] = mark.markRef()
			}
			marks := pmdoc.FindMarks(current, keys)
			for index, mark := range anchors {
				found, ok := marks[keys[index]]
				if !ok {
					continue
				}
				reanchors = append(reanchors, reanchor{mark: mark, range_: found.Range, attrs: found.Attrs})
			}
		}
		write := target
		if len(reanchors) > 0 {
			scratch := newDocumentCopy()
			scratchFragment := scratch.GetXmlFragment(fragmentName)
			if err := scratch.TransactE(func(txn *crdt.Transaction) error {
				if err := writeJudged(txn, scratchFragment, target); err != nil {
					return err
				}
				finder := pmdoc.NewQuoteFinder(target)
				writer := pmdoc.NewMarkWriter(scratchFragment)
			reanchors:
				for _, reanchor := range reanchors {
					occurrences, err := finder.NearestFirst(reanchor.mark.anchor.Quote, reanchor.range_.From)
					if errors.Is(err, pmdoc.ErrTargetNotFound) {
						continue
					}
					if err != nil {
						return reanchorError(reanchor.mark, err)
					}
					mark := pmdoc.Mark{Type: reanchor.mark.markType, Attrs: reanchor.attrs}
					var notAllowed []error
					for _, occurrence := range occurrences {
						refused := writer.Mark(txn, occurrence, mark)
						if refused == nil || errors.Is(refused, pmdoc.ErrTargetNotFound) {
							continue reanchors
						}
						if !errors.Is(refused, pmdoc.ErrMarkNotAllowed) {
							return reanchorError(reanchor.mark, refused)
						}
						notAllowed = append(notAllowed, refused)
					}
					return reanchorError(reanchor.mark, notAllowed...)
				}
				var err error
				write, err = pmdoc.ReadInTransaction(txn, scratchFragment)
				return err
			}); err != nil {
				return err
			}
		}
		var updateErr error
		transact(func(transaction *crdt.Transaction) {
			if length := fragment.Len(); repairing && length > 0 {
				fragment.Delete(transaction, 0, length)
			}
			updateErr = writeJudged(transaction, fragment, write)
		})
		return updateErr
	})
	if err != nil && !(unchanged && errors.Is(err, websocket.ErrNoChanges)) {
		var refused *textRefusalError
		if errors.As(err, &refused) {
			return Stored{}, refused.error
		}
		return Stored{}, wrapUnlessTooLarge(err, "replace live document")
	}
	if roomRead != nil {
		authors, err := s.pendingRoomAuthors(ctx, tx, artifactID, joinedLiveWrite(ctx, artifactID))
		if err == nil {
			err = holdRoomRemovals(ctx, tx, artifactID, roomRead, authors)
		}
		if err != nil {
			return Stored{}, err
		}
	}
	ledger := ledgerFrom(ctx)
	ledger.wroteReadBack(artifactID, read)
	ledger.wroteWholeText(artifactID, canonical, written.tree, repaired)
	return Stored{Markdown: canonical, Tree: written.tree}, nil
}

var anchorKinds = map[string]string{
	string(MarkAsk):        "ask",
	string(MarkComment):    "comment",
	string(MarkSuggestion): "suggestion",
}

func reanchorError(mark anchoredMark, causes ...error) error {
	kind, named := anchorKinds[mark.markType]
	places := make([]refusedPlace, 0, len(causes))
	for _, cause := range causes {
		var notAllowed *pmdoc.MarkNotAllowedError
		if !named || !errors.As(cause, &notAllowed) {
			return fmt.Errorf("%w: re-anchor %s %s: %v", ErrDocSchema, mark.markType, mark.anchor.MarkID, errors.Join(causes...))
		}
		place := notAllowed.Place()
		if index := slices.IndexFunc(places, func(seen refusedPlace) bool { return seen.singular == place }); index >= 0 {
			if !slices.Contains(places[index].at, notAllowed.At) {
				places[index].at = append(places[index].at, notAllowed.At)
			}
			continue
		}
		places = append(places, refusedPlace{singular: place, plural: notAllowed.PlacePlural(), at: []int{notAllowed.At}})
	}
	them, distinct := "it", 0
	for _, place := range places {
		distinct += len(place.at)
	}
	if distinct > 1 {
		them = "them"
	}
	counted := make([]string, len(places))
	for index, place := range places {
		counted[index] = place.String()
	}
	return fmt.Errorf("%w: the open %s anchored on %q would land in %s, where its mark is not allowed, and the upload leaves its quote nowhere it may stand; move that text out of %s, or resolve the %s first",
		ErrInvalidMarkdown, kind, mark.anchor.Quote, placeList(counted), them, kind)
}

type refusedPlace struct {
	singular string
	plural   string
	at       []int
}

func (p refusedPlace) String() string {
	count := len(p.at)
	if count < 2 || p.plural == "" {
		return p.singular
	}
	if count < len(spelledCounts) {
		return spelledCounts[count] + " " + p.plural
	}
	return strconv.Itoa(count) + " " + p.plural
}

var spelledCounts = [...]string{2: "two", 3: "three", 4: "four", 5: "five", 6: "six", 7: "seven", 8: "eight", 9: "nine", 10: "ten"}

func placeList(places []string) string {
	if len(places) < 2 {
		return strings.Join(places, "")
	}
	return strings.Join(places[:len(places)-1], ", ") + " and " + places[len(places)-1]
}

type personScopeKey struct{}

func WithPersonScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, personScopeKey{}, true)
}

func writtenByPerson(ctx context.Context, actor model.Actor) bool {
	if actor.Kind == "user" {
		return true
	}
	marked, _ := ctx.Value(personScopeKey{}).(bool)
	return marked
}

func (s *Service) refuseDroppedAskBlocks(ctx context.Context, artifactID string, target *pmdoc.Node, by dropper) error {
	q := s.queryFrom(ctx)
	open, err := s.openAskBlocks(ctx, artifactID)
	if err != nil {
		return err
	}
	held := openAskBlockIDs(target)
	for id := range held {
		delete(open, id)
	}
	if err := refuseLostAskBlocks(open); err != nil {
		return &ErrInvalidAskBlock{Reason: err}
	}
	return answerDroppedAnsweredAsks(ctx, q, artifactID, target, func(blockID string) bool {
		_, kept := held[blockID]
		return !kept
	}, by, true)
}

func (s *Service) refuseBatchDroppedAskBlocks(ctx context.Context, artifactID string, dropped map[string]struct{}, after *pmdoc.Node, by dropper, record bool) error {
	q := s.queryFrom(ctx)
	open, err := s.openAskBlocks(ctx, artifactID)
	if err != nil {
		return err
	}
	for id := range open {
		if _, batch := dropped[id]; !batch {
			delete(open, id)
		}
	}
	if err := refuseLostAskBlocks(open); err != nil {
		return &ErrInvalidAskBlock{Reason: err}
	}
	if !record {
		if by.person {
			return nil
		}
		return refuseDroppedAnsweredAsks(ctx, q, artifactID, after, droppedBlock(dropped), false)
	}
	return answerDroppedAnsweredAsks(ctx, q, artifactID, after, droppedBlock(dropped), by, false)
}

func droppedBlock(dropped map[string]struct{}) func(blockID string) bool {
	return func(blockID string) bool {
		_, lost := dropped[blockID]
		return lost
	}
}

func (s *Service) openAskBlocks(ctx context.Context, artifactID string) (map[string]struct{}, error) {
	rows, err := s.queryFrom(ctx).Query(ctx, `
		select block_id from asks
		where block_artifact_id = $1 and state = 'open' and block_id is not null
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read open ask blocks: %w", err)
	}
	defer rows.Close()
	open := map[string]struct{}{}
	for rows.Next() {
		var blockID string
		if err := rows.Scan(&blockID); err != nil {
			return nil, fmt.Errorf("scan open ask block: %w", err)
		}
		open[blockID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read open ask blocks: %w", err)
	}
	return open, nil
}

func refuseLostAskBlocks(lost map[string]struct{}) error {
	if len(lost) == 0 {
		return nil
	}
	blockIDs := make([]string, 0, len(lost))
	for blockID := range lost {
		blockIDs = append(blockIDs, blockID)
	}
	sort.Strings(blockIDs)
	if len(blockIDs) == 1 {
		return fmt.Errorf(
			"this write removes the open ask block %s, whose question a person can still answer; "+
				"answer or resolve its ask, or remove the block in the document editor, before this write",
			blockIDs[0],
		)
	}
	return fmt.Errorf(
		"this write removes the open ask blocks %s, whose questions a person can still answer; "+
			"answer or resolve each ask, or remove the blocks in the document editor, before this write",
		strings.Join(blockIDs, ", "),
	)
}

type ErrAnsweredAskKept struct {
	Asks []KeptAsk
}

type KeptAsk struct {
	Ask, Question, Block, RetypedTo string
}

func (e *ErrAnsweredAskKept) Error() string {
	refusals := make([]string, len(e.Asks))
	for index, ask := range e.Asks {
		if ask.RetypedTo != "" {
			refusals[index] = fmt.Sprintf("ask %s, asking %q, is answered; an agent cannot retype its ask block %s to %s",
				ask.Ask, ask.Question, ask.Block, ask.RetypedTo)
			continue
		}
		refusals[index] = fmt.Sprintf("ask %s, asking %q, is answered; an agent cannot remove its ask block %s from this document",
			ask.Ask, ask.Question, ask.Block)
	}
	return strings.Join(refusals, ". ")
}

func refuseDroppedAnsweredAsks(ctx context.Context, q store.Queryer, artifactID string, after *pmdoc.Node, lost func(blockID string) bool, standing bool) error {
	rows, err := q.Query(ctx, `
		select k.id::text, k.block_id, k.question, k.issue_key,
		       d.issue_key, coalesce(d.project_key, ''), d.session_id, d.slug, d.kind, d.is_primary
		from asks k
		join artifacts d on d.id = k.block_artifact_id
		where k.block_artifact_id = $1 and k.state = 'answered' and k.block_id is not null
		  and (not $2 or exists (
			select 1 from document_blocks b
			where b.artifact_id = k.block_artifact_id and b.block_id = k.block_id and b.type = any($3::text[])))
		order by k.block_id
	`, artifactID, standing, pmdoc.WaitingTypes())
	if err != nil {
		return fmt.Errorf("read answered ask blocks: %w", err)
	}
	defer rows.Close()
	var kept []KeptAsk
	var blockIDs []string
	for rows.Next() {
		var askID, blockID, question, project, slug, kind string
		var askIssue, documentIssue, session *string
		var primary bool
		if err := rows.Scan(&askID, &blockID, &question, &askIssue, &documentIssue, &project, &session, &slug, &kind, &primary); err != nil {
			return fmt.Errorf("scan answered ask block: %w", err)
		}
		if !lost(blockID) {
			continue
		}
		ask := text.Ref{Project: project, Document: slug, ID: askID}
		if askIssue != nil {
			ask.IssueKey = *askIssue
		}
		kept = append(kept, KeptAsk{
			Ask:      refs.AskRef(ask),
			Question: question,
			Block:    refs.BlockRef(refs.ArtifactRef(documentIssue, project, session, slug, kind, primary), blockID),
		})
		blockIDs = append(blockIDs, blockID)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read answered ask blocks: %w", err)
	}
	if len(kept) == 0 {
		return nil
	}
	retyped := make(map[string]string, len(blockIDs))
	for _, blockID := range blockIDs {
		retyped[blockID] = ""
	}
	pmdoc.Walk(after, func(node *pmdoc.Node) bool {
		id := node.ID()
		if held, wanted := retyped[id]; wanted && held == "" && !pmdoc.TypeWaitsOnPerson(node.Type) {
			retyped[id] = node.Type
		}
		return true
	})
	for index, blockID := range blockIDs {
		kept[index].RetypedTo = retyped[blockID]
	}
	return &ErrAnsweredAskKept{Asks: kept}
}

func droppedAskBlocks(before, after *pmdoc.Node) map[string]struct{} {
	kept := openAskBlockIDs(after)
	var dropped map[string]struct{}
	pmdoc.WalkAskBlocks(before, func(id string) {
		if id == "" {
			return
		}
		if _, held := kept[id]; held {
			return
		}
		if dropped == nil {
			dropped = map[string]struct{}{}
		}
		dropped[id] = struct{}{}
	})
	return dropped
}

func (s *Service) Text(ctx context.Context, artifactID string) (string, error) {
	read, tree, err := s.readDocument(ctx, artifactID)
	switch {
	case err != nil:
		return "", err
	case read != nil:
		return read.markdown, nil
	case tree == nil:
		return "", nil
	}
	return documentMarkdown(tree)
}

func (s *Service) TextWithToken(ctx context.Context, artifactID string) (string, string, error) {
	stored, token, err := s.latestText(ctx, artifactID, true)
	return stored.Text, token, err
}

func (s *Service) TextWithSchemaVersion(ctx context.Context, artifactID string) (versions.Stored, error) {
	stored, _, err := s.latestText(ctx, artifactID, false)
	return stored, err
}

func (s *Service) latestText(ctx context.Context, artifactID string, withToken bool) (versions.Stored, string, error) {
	var stored versions.Stored
	var token string
	err := s.readBeforeAnswer(ctx, artifactID, func() (*pmdoc.Node, string, error) {
		var served bool
		var err error
		stored, token, served, err = s.storedText(ctx, artifactID)
		if err != nil || served {
			return nil, "", err
		}
		read, tree, err := s.readDocument(ctx, artifactID)
		switch {
		case err != nil:
			return nil, "", err
		case read != nil:
			stored, token = versions.Stored{Text: read.markdown}, read.token
		case tree == nil:
			stored, token = versions.Stored{}, ""
		case !withToken:
			stored.Text, err = documentMarkdown(tree)
		default:
			stored.Text, token, err = renderTokenTree(tree)
		}
		return tree, stored.Text, err
	})
	if err != nil {
		return versions.Stored{}, "", err
	}
	return stored, token, nil
}

func (s *Service) readBeforeAnswer(ctx context.Context, room string, read func() (tree *pmdoc.Node, rendering string, err error)) error {
	var settled readSettlements
	for {
		tree, rendering, err := read()
		if err != nil {
			return err
		}
		if !s.settleBeforeAnswer(ctx, room, tree, rendering, settled) {
			return nil
		}
		if settled.attempts == 0 {
			settled.deadline = s.clock.Now().Add(readSettleBudget)
		}
		settled.attempts++
		settled.err = s.settleOwedNow(ctx, room, settled.deadline)
	}
}

const (
	readSettleAttempts = 3
	readSettleBudget   = 3 * time.Second
)

type readSettlements struct {
	attempts int
	deadline time.Time
	err      error
}

func (s *Service) settleBeforeAnswer(ctx context.Context, room string, tree *pmdoc.Node, rendering string, settled readSettlements) bool {
	if ledgerFrom(ctx).inTransaction() {
		return false
	}
	if tree != nil && !pmdoc.TextHoldsAt(tree) || tree == nil && strings.IndexByte(rendering, '@') < 0 {
		return false
	}
	owed, err := s.settlementOwed(ctx, room, nil)
	if err != nil {
		s.log().Warn("dispatch: a read could not tell whether its document owes a settlement", "room", room, "error", err)
		return false
	}
	if !owed {
		return false
	}
	if tree == nil {
		held, inRoom, heldErr := s.heldTree(ctx, room)
		if heldErr == nil && !inRoom {
			held, heldErr = s.storedTree(ctx, room)
		}
		if tree, err = held, heldErr; err != nil {
			s.log().Warn("dispatch: a read could not read its document's tree to tell whether its email links read back", "room", room, "error", err)
			return false
		}
		if tree == nil {
			return false
		}
		rendering = ""
	}
	_, changed, err := fallBackEmailLinks(tree, rendering)
	if err != nil {
		s.log().Warn("dispatch: a read could not tell whether its document's email links read back", "room", room, "error", err)
		return false
	}
	if !changed {
		return false
	}
	if settled.attempts == readSettleAttempts {
		s.log().Warn("dispatch: a read answers a document whose email links still do not read back after its settlements",
			"room", room, "attempts", settled.attempts, "error", settled.err)
		return false
	}
	if ctx.Err() != nil || s.stopping.Load() {
		return false
	}
	return true
}

type documentReadMode uint8

const (
	readTreeOnly documentReadMode = iota
	readRendered
	readRenderedWithAsks
)

func (s *Service) readDocument(ctx context.Context, artifactID string) (*documentRead, *pmdoc.Node, error) {
	return s.readDocumentMode(ctx, artifactID, readRendered)
}

func (s *Service) readDocumentMode(ctx context.Context, artifactID string, mode documentReadMode) (*documentRead, *pmdoc.Node, error) {
	read, tree, held, err := s.heldDocument(ctx, artifactID, mode)
	if err != nil || held {
		return read, tree, err
	}
	return s.coldRead(ctx, artifactID)
}

func (s *Service) heldTree(ctx context.Context, artifactID string) (*pmdoc.Node, bool, error) {
	_, tree, held, err := s.heldDocument(ctx, artifactID, readTreeOnly)
	return tree, held, err
}

func (s *Service) heldDocument(ctx context.Context, artifactID string, mode documentReadMode) (*documentRead, *pmdoc.Node, bool, error) {
	if err := s.awaitRoomRecovery(ctx, artifactID); err != nil {
		return nil, nil, false, err
	}
	fork, err := s.joinRead(ctx, artifactID)
	if err != nil {
		return nil, nil, false, err
	}
	if fork != nil {
		tree, err := s.readForkTree(fork)
		return nil, tree.Node(), true, err
	}
	if s.srv.GetDoc(artifactID) == nil {
		return nil, nil, false, nil
	}
	head, deletes, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return nil, nil, false, err
	}
	live := s.residentRoomAt(artifactID, deletes)
	if live == nil {
		return nil, nil, false, nil
	}
	if mode != readTreeOnly && s.roomHoldsHead(live, head) {
		if rendering := s.renderingOf(live); rendering != nil {
			read, tree, err := rendering.residentRead(ctx, live, mode == readRenderedWithAsks)
			return read, tree, true, err
		}
	}
	tree, err := s.residentTree(ctx, artifactID, live, head)
	return nil, tree, true, err
}

func (s *Service) residentTree(ctx context.Context, artifactID string, live *crdt.Doc, head int64) (*pmdoc.Node, error) {
	if !s.roomHoldsHead(live, head) {
		unstored, err := s.unstoredShare(artifactID, live)
		if err != nil {
			return nil, err
		}
		return s.storedWithUpdates(ctx, artifactID, unstored)
	}
	return s.liveTree(live)
}

func (s *Service) loadTree(ctx context.Context, artifactID string) (*pmdoc.Node, *guardedLoadResult, error) {
	tree, held, err := s.heldTree(ctx, artifactID)
	if err != nil || held {
		return tree, nil, err
	}
	loaded, err := loadRoomHistory(ctx, s.persistence, artifactID)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, nil, err
		}
		s.failRoom(artifactID, err)
		return nil, nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	if len(loaded.Update) == 0 && len(loaded.guarded) == 0 {
		return nil, &loaded, nil
	}
	doc := newDocumentCopy()
	if err := decodeStoredState(doc, loaded.Update); err != nil {
		s.failRoom(artifactID, fmt.Errorf("decode live document: %w", err))
		return nil, nil, fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
	}
	if err := restoreGuardedScratch(doc, loaded.guarded); err != nil {
		return nil, nil, fmt.Errorf("judge the stored document's guarded part: %w", err)
	}
	tree, err = treeOf(doc)
	return tree, &loaded, err
}

func renderTokenTree(tree *pmdoc.Node) (string, string, error) {
	markdown, err := documentMarkdown(tree)
	if err != nil {
		return "", "", err
	}
	token, err := nodeToken(tree)
	if err != nil {
		return "", "", err
	}
	return markdown, token, nil
}

func (s *Service) Blocks(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error) {
	_, blocks, err := s.TextWithBlocks(ctx, artifactID)
	return blocks, err
}

func (s *Service) TextWithBlocks(ctx context.Context, artifactID string) (string, []model.ArtifactBlock, error) {
	var read blocksRead
	err := s.readBeforeAnswer(ctx, artifactID, func() (*pmdoc.Node, string, error) {
		var err error
		read, err = s.readBlocks(ctx, artifactID)
		return read.tree, read.rendered.markdown, err
	})
	if err != nil {
		return "", nil, err
	}
	return read.rendered.markdown, read.ownBlocks(), nil
}

func (s *Service) TextWithBlocksAsItStands(ctx context.Context, artifactID string) (string, []model.ArtifactBlock, error) {
	markdown, blocks, _, err := s.textWithBlocksAndState(ctx, artifactID)
	return markdown, blocks, err
}

func (s *Service) textWithBlocksAndState(ctx context.Context, artifactID string) (markdown string, blocks []model.ArtifactBlock, hasState bool, err error) {
	read, err := s.readBlocks(ctx, artifactID)
	if err != nil {
		return "", nil, false, err
	}
	return read.rendered.markdown, read.ownBlocks(), read.cached != nil || read.tree != nil, nil
}

type blocksRead struct {
	tree     *pmdoc.Node
	cached   *documentRead
	rendered renderedDocument
}

func (s *Service) readBlocks(ctx context.Context, artifactID string) (blocksRead, error) {
	read, tree, err := s.readDocument(ctx, artifactID)
	switch {
	case err != nil:
		return blocksRead{}, err
	case read != nil:
		return blocksRead{tree: tree, cached: read, rendered: renderedDocument{markdown: read.markdown, token: read.token}}, nil
	case tree == nil:
		return blocksRead{}, nil
	}
	rendered, err := renderDocumentTree(tree)
	if err != nil {
		return blocksRead{}, err
	}
	return blocksRead{tree: tree, rendered: rendered}, nil
}

func (r blocksRead) ownBlocks() []model.ArtifactBlock {
	if r.cached != nil {
		return slices.Clone(r.cached.blocks)
	}
	return r.rendered.blocks
}

func (s *Service) TextWithTokenAndBlocks(ctx context.Context, artifactID string) (string, string, []model.ArtifactBlock, error) {
	var read blocksRead
	err := s.readBeforeAnswer(ctx, artifactID, func() (*pmdoc.Node, string, error) {
		var err error
		if read, err = s.readBlocks(ctx, artifactID); err != nil {
			return nil, "", err
		}
		if read.rendered.tokenErr != nil {
			return nil, "", read.rendered.tokenErr
		}
		return read.tree, read.rendered.markdown, nil
	})
	if err != nil {
		return "", "", nil, err
	}
	return read.rendered.markdown, read.rendered.token, read.ownBlocks(), nil
}

func documentBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	rendered, err := renderDocumentTree(tree)
	if err != nil {
		return "", nil, err
	}
	return rendered.markdown, rendered.blocks, nil
}

func ReadStoredVersion(stored versions.Stored) (*pmdoc.Node, error) {
	tree, err := stored.Tree()
	if errors.Is(err, pmdoc.ErrUnknownElement) {
		return nil, newerContent(err)
	}
	if err != nil {
		return nil, err
	}
	return tree, nil
}

var versionBlockIDNamespace = uuid.MustParse("3bd9c1cc-463e-4926-b80f-547a64560898")

func VersionRenderingBlocks(stored versions.Stored) (string, []model.ArtifactBlock, error) {
	if err := stored.Admit(); err != nil {
		return "", nil, documentSchemaError(err)
	}
	sum := sha256.Sum256([]byte(stored.Text))
	const prefix = 2*sha256.Size + 1
	name := make([]byte, prefix, prefix+20)
	hex.Encode(name, sum[:])
	name[prefix-1] = '\n'
	n := 0
	mint := func() string {
		name = strconv.AppendInt(name[:prefix], int64(n), 10)
		n++
		return uuid.NewSHA1(versionBlockIDNamespace, name).String()
	}
	tree, err := pmdoc.ParseRenderingWithBlockIDs(pmdoc.LineFeeds(stored.Text), mint)
	if err != nil {
		return "", nil, documentSchemaError(err)
	}
	return documentBlocks(tree)
}

func VersionBlocks(stored versions.Stored) (string, []model.ArtifactBlock, error) {
	markdown, blocks, err := VersionRenderingBlocks(stored)
	if err != nil {
		return "", nil, err
	}
	typed := slices.DeleteFunc(blocks, func(block model.ArtifactBlock) bool {
		return !pmdoc.IsTypedBlock(block.Type)
	})
	return markdown, typed, nil
}

func renderDocumentTree(tree *pmdoc.Node) (renderedDocument, error) {
	valid, err := pmdoc.ValidateDocument(tree, "TableRows")
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	rows, err := valid.TableRows()
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	return assembleRenderedBlocks(valid, rows, nil)
}

type renderedDocument struct {
	markdown string
	blocks   []model.ArtifactBlock
	token    string
	tokenErr error
}

func assembleRenderedBlocks(tree pmdoc.ValidDocument, rows map[string][]pmdoc.TableRow, rendered *layoutRendering) (renderedDocument, error) {
	tableDescendants, err := tree.TableDescendantIDs()
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	tokens := documentTokens(tree)
	if tokens.blocksErr != nil {
		return renderedDocument{}, documentSchemaError(tokens.blocksErr)
	}
	var markdown string
	var offsets []pmdoc.BlockOffset
	if rendered != nil {
		markdown, offsets = rendered.markdown, rendered.offsets
	} else {
		markdown, offsets, err = documentMarkdownValidWithOffsets(tree)
		if err != nil {
			return renderedDocument{}, err
		}
	}
	tables := make(map[string]*model.BlockTable, len(rows))
	blocks := make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{
			ID:            offset.ID,
			Type:          offset.Type,
			From:          offset.From,
			To:            offset.To,
			Token:         tokens.blocks[offset.ID],
			Attributes:    offset.Attributes,
			DescendantIDs: tableDescendants[offset.ID],
		}
		if offset.Type != "table" {
			continue
		}
		table, listed := tables[offset.ID]
		if !listed {
			table = blockTable(rows[offset.ID])
			tables[offset.ID] = table
		}
		blocks[index].Table = table
	}
	return renderedDocument{markdown: markdown, blocks: blocks, token: tokens.document, tokenErr: tokens.documentErr}, nil
}

func blockTable(rows []pmdoc.TableRow) *model.BlockTable {
	table := &model.BlockTable{Rows: make([]model.BlockTableRow, len(rows))}
	for index, row := range rows {
		cells := make([]model.BlockTableCell, len(row.Cells))
		for column, cell := range row.Cells {
			cells[column] = model.BlockTableCell(cell)
		}
		table.Rows[index] = model.BlockTableRow{ID: row.ID, Index: row.Index, Cells: cells}
	}
	return table
}

func (s *Service) BlockPath(ctx context.Context, artifactID, blockID string) (model.BlockPath, error) {
	read, tree, err := s.readDocument(ctx, artifactID)
	if err != nil {
		return model.BlockPath{}, err
	}
	if read != nil {
		path, ok := read.paths[blockID]
		if !ok {
			return model.BlockPath{}, fmt.Errorf("%w: block %q", pmdoc.ErrTargetNotFound, blockID)
		}
		return modelBlockPath(path), nil
	}
	if tree == nil {
		return model.BlockPath{}, fmt.Errorf("%w: block %q", pmdoc.ErrTargetNotFound, blockID)
	}
	s.renderPaths.blockPathWalks.Add(1)
	path, err := pmdoc.BlockPathOf(tree, blockID)
	if err != nil {
		return model.BlockPath{}, err
	}
	return modelBlockPath(path), nil
}

func modelBlockPath(path pmdoc.BlockPath) model.BlockPath {
	out := model.BlockPath{ID: path.ID, Type: path.Type, Path: make([]model.BlockPathEntry, len(path.Path))}
	for index, entry := range path.Path {
		out.Path[index] = model.BlockPathEntry(entry)
	}
	if path.Table != nil {
		table := model.TablePosition(*path.Table)
		out.Table = &table
	}
	return out
}

func (s *Service) JoinWrite(ctx context.Context, artifactID string) error {
	if s.shuttingDown(artifactID) {
		return ErrServiceUnavailable
	}
	if _, joined := txFromContext(ctx); !joined {
		return errUnjoined
	}
	_, err := s.joinLiveWrite(ctx, ledgerFrom(ctx), artifactID)
	return err
}

func (s *Service) SnapshotVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error) {
	return s.snapshotVersion(ctx, artifactID, actor, false, decisionStepCases{})
}

func (s *Service) SettleVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error) {
	return s.snapshotVersion(ctx, artifactID, actor, true, decisionStepCases{})
}

func (s *Service) snapshotVersion(ctx context.Context, artifactID string, actor model.Actor, settles bool, steps decisionStepCases) (VersionResult, error) {
	ctx = commentMarkOperation(ctx)
	tx, joined := txFromContext(ctx)
	if !joined {
		return VersionResult{}, errUnjoined
	}
	rendered, capture, err := s.captureRepairedTextAndAuthors(ctx, artifactID, nil)
	if err != nil {
		return VersionResult{}, err
	}
	latest, err := latestVersion(ctx, tx, artifactID)
	if err != nil {
		return VersionResult{}, err
	}
	if latest.holds(rendered.markdown) {
		return VersionResult{Version: latest.Version, held: rendered}, nil // kept for one release: decisions-step
	}
	if !pmdoc.OtherRenderer(latest.rendererVersion) {
		changed, err := contentChangedSinceVersion(ctx, tx, artifactID, latest.docUpdateVersion)
		if err != nil {
			return VersionResult{}, err
		}
		if !changed && readsAs(latest.markdown, latest.schemaVersion, rendered.markdown) {
			return VersionResult{Version: latest.Version, held: rendered}, nil // kept for one release: decisions-step
		}
	}
	mergeAuthor(capture.authors, actor)
	owner, open, err := lockArtifactOwner(ctx, tx, artifactID)
	if err != nil {
		return VersionResult{}, err
	}
	if err := s.retiredWriteRefusal(ctx, tx, artifactID, owner); err != nil {
		return VersionResult{}, err
	}
	if !open && !isOwnerVerified(ctx) {
		return VersionResult{}, ErrIssueClosed
	}
	if err := holdRoomRemovals(ctx, tx, artifactID, roomReadTree(ctx, artifactID, rendered.tree), capture.roomAuthors()); err != nil {
		return VersionResult{}, err
	}
	closedIssue := settles && !open
	result, err := s.writeVersionTx(ctx, tx, artifactID, rendered, actor, &versionWrite{
		authors:          actorSlice(capture.authors),
		capture:          &capture,
		docUpdateVersion: rendered.head,
		steps:            steps, // kept for one release: decisions-step
		closedIssue:      closedIssue,
		settlement:       settles,
	})
	if err != nil {
		return VersionResult{}, err
	}
	if err := s.settledEditNotice(ctx, tx, artifactID, closedIssue, result.version.Number, actorSlice(capture.authors), capture.latest); err != nil {
		return VersionResult{}, err
	}
	return VersionResult{Version: result.version, Wrote: true, Changes: result.changes, Blocks: result.blocks}, nil
}

func readsAs(stored string, declared int, markdown string) bool {
	if pmdoc.AdmitDeclared(declared) != nil {
		return false
	}
	again, rendered := renderAgain(stored)
	return rendered && pmdoc.SameRendering(again, markdown)
}

func renderAgain(stored string) (string, bool) {
	again, read, err := pmdoc.RenderingOf(stored)
	if read {
		countDocumentRender(again)
	}
	return again, err == nil
}

func holdsRendering(stored string, stamp *int, declared int, rendering string) bool {
	return stored == rendering || pmdoc.OtherRenderer(stamp) && readsAs(stored, declared, rendering)
}

var versionTextRead = `
		select case when $3::integer is null then ''
		            when ` + versions.DocumentSizeOf("v") + ` = $3 or v.renderer_version is distinct from $4
		            then ` + versions.TextOf("v") + ` end,
		       v.renderer_version, coalesce(` + versions.SchemaVersionOf("v") + `, 0)
		from artifact_versions v
		where v.artifact_id = $1 and v.number = $2 and ` + versions.IsDocument("v")

func readVersionText(ctx context.Context, tx pgx.Tx, artifactID string, number int, rendering *string) (stored *string, stamp *int, declared int, err error) {
	var size any
	if rendering != nil {
		size = len(*rendering)
	}
	err = tx.QueryRow(ctx, versionTextRead, artifactID, number, size, pmdoc.RendererVersion).Scan(&stored, &stamp, &declared)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, 0, nil
	}
	if err != nil {
		return nil, nil, 0, fmt.Errorf("read document version %d: %w", number, err)
	}
	return stored, stamp, declared, nil
}

func (s *Service) prevalidateLiveOperations(ctx context.Context, tx pgx.Tx, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition, actor model.Actor) ([]tableAnchorSnapshot, error) {
	tree, err := s.prevalidationTree(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	snapshots, err := s.prevalidateOperations(ctx, artifactID, tree, ops)
	if err != nil {
		return nil, s.qualifyPlacementRetries(ctx, tx, artifactID, tree, &batchWrite{ops: ops, precondition: precondition}, actor, func() (string, error) {
			return documentMarkdown(tree)
		}, func() (*crdt.Doc, error) { return s.joinRead(ctx, artifactID) }, err)
	}
	return snapshots, nil
}

func (s *Service) prevalidationTree(ctx context.Context, artifactID string) (*pmdoc.Node, error) {
	if write := joinedLiveWrite(ctx, artifactID); write == nil || write.fork != nil || len(write.updates) > 0 {
		return s.docTree(ctx, artifactID)
	}
	live, err := s.residentRoom(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	if live != nil {
		return s.liveTree(live)
	}
	return s.storedTree(ctx, artifactID)
}

var (
	tableAskAnchorsQuery = `
		select id::text, anchor->>'mark_id', state
		from asks
		where ` + asksAnchorTarget.anchoredOn() + ` and anchor->>'mark_id' = any($2::text[])
	`
	tableCommentAnchorsQuery = `
		select id::text, anchor->>'mark_id', resolved
		from comments
		where ` + commentsAnchorTarget.anchoredOn() + ` and anchor->>'mark_id' = any($2::text[])
	`
)

func checkTableAnchorRows(ctx context.Context, tx pgx.Tx, artifactID string, snapshots []tableAnchorSnapshot) error {
	byMark := make(map[string]tableAnchorSnapshot)
	for _, snapshot := range snapshots {
		for _, markID := range snapshot.markIDs {
			byMark[markID] = snapshot
		}
	}
	if len(byMark) == 0 {
		return nil
	}
	markIDs := make([]string, 0, len(byMark))
	for markID := range byMark {
		markIDs = append(markIDs, markID)
	}
	sort.Strings(markIDs)
	seen := make(map[string]struct{}, len(markIDs))
	var active []string
	rows, err := tx.Query(ctx, tableAskAnchorsQuery, artifactID, markIDs)
	if err != nil {
		return fmt.Errorf("read table ask anchors: %w", err)
	}
	for rows.Next() {
		var id, markID, state string
		if err := rows.Scan(&id, &markID, &state); err != nil {
			rows.Close()
			return fmt.Errorf("scan table ask anchor: %w", err)
		}
		seen[markID] = struct{}{}
		if state == "open" {
			active = append(active, "ask "+id+" (anchor "+markID+")")
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate table ask anchors: %w", err)
	}
	rows.Close()

	rows, err = tx.Query(ctx, tableCommentAnchorsQuery, artifactID, markIDs)
	if err != nil {
		return fmt.Errorf("read table comment anchors: %w", err)
	}
	for rows.Next() {
		var id, markID string
		var resolved bool
		if err := rows.Scan(&id, &markID, &resolved); err != nil {
			rows.Close()
			return fmt.Errorf("scan table comment anchor: %w", err)
		}
		seen[markID] = struct{}{}
		if !resolved {
			active = append(active, "comment "+id+" (anchor "+markID+")")
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate table comment anchors: %w", err)
	}
	rows.Close()
	for _, markID := range markIDs {
		if _, found := seen[markID]; !found {
			snapshot := byMark[markID]
			return &ErrInvalidOp{Field: "index", Reason: fmt.Sprintf("%s index %d has unindexed anchor mark: %s", snapshot.axis, snapshot.index, markID)}
		}
	}
	if len(active) == 0 {
		return nil
	}
	sort.Strings(active)
	first := byMark[markIDs[0]]
	return &ErrInvalidOp{Field: "index", Reason: fmt.Sprintf("%s index %d would remove active anchors: %s", first.axis, first.index, strings.Join(active, ", "))}
}

func (s *Service) warmLiveDocument(ctx context.Context, artifactID string) error {
	err := s.srv.Apply(ctx, artifactID, func(_ *crdt.Doc, _ func(func(*crdt.Transaction))) {})
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return err
	}
	return nil
}

func (s *Service) currentToken(ctx context.Context, artifactID string) (string, error) {
	tree, err := s.answerTree(ctx, artifactID)
	if err != nil {
		return "", err
	}
	return nodeToken(tree)
}

func (s *Service) answerTree(ctx context.Context, artifactID string) (*pmdoc.Node, error) {
	if err := s.repairUnjoinedEmailLinks(ctx, artifactID); err != nil {
		return nil, err
	}
	tree, err := s.docTree(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	repaired, err := s.repairJoinedEmailLinks(ctx, artifactID, tree)
	if err != nil {
		return nil, err
	}
	if repaired {
		return s.docTree(ctx, artifactID)
	}
	return tree, nil
}

func (s *Service) repairUnjoinedEmailLinks(ctx context.Context, artifactID string) error {
	if _, joined := txFromContext(ctx); !joined || joinedLiveWrite(ctx, artifactID) != nil {
		return nil
	}
	needed, err := s.unjoinedRepairNeeded(ctx, artifactID)
	if err != nil || !needed {
		return err
	}
	_, err = s.writeOwedEmailLinks(ctx, artifactID)
	return err
}

func (s *Service) unjoinedRepairNeeded(ctx context.Context, artifactID string) (bool, error) {
	if s.srv.GetDoc(artifactID) == nil {
		return s.settlementOwed(ctx, artifactID, nil)
	}
	head, deletes, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return false, err
	}
	live := s.residentRoomAt(artifactID, deletes)
	if live == nil {
		return s.settlementOwed(ctx, artifactID, nil)
	}
	tree, err := s.residentTree(ctx, artifactID, live, head)
	if err != nil || !pmdoc.TextHoldsAt(tree) {
		return false, nil
	}
	owed, err := s.settlementOwed(ctx, artifactID, nil)
	if err != nil || !owed {
		return false, err
	}
	_, changed, err := fallBackEmailLinks(tree, "")
	return changed, err
}

func (s *Service) repairJoinedEmailLinks(ctx context.Context, artifactID string, tree *pmdoc.Node) (bool, error) {
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil || write.emailLinksChecked || !pmdoc.TextHoldsAt(tree) {
		return false, nil
	}
	owed, err := s.settlementOwed(ctx, artifactID, write.state)
	if err != nil || !owed {
		return false, err
	}
	return s.writeOwedEmailLinks(ctx, artifactID)
}

func (s *Service) writeOwedEmailLinks(ctx context.Context, artifactID string) (bool, error) {
	err := s.applyLiveOperation(withSettlementOwed(ctx), artifactID, SettlementActor, liveWriteOptions{}, func(*crdt.Doc, pmdoc.ValidDocument, func(func(*crdt.Transaction))) error {
		return nil
	})
	switch {
	case errors.Is(err, websocket.ErrNoChanges):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("give the document the base's email links its settlement owes it: %w", err)
	}
	return true, nil
}

type settlementOwedContextKey struct{}

func withSettlementOwed(ctx context.Context) context.Context {
	return context.WithValue(ctx, settlementOwedContextKey{}, true)
}

func knownSettlementOwed(ctx context.Context) bool {
	owed, _ := ctx.Value(settlementOwedContextKey{}).(bool)
	return owed
}

func restateOutcome(outcome *EditOutcome, start *editBatch) func(fellBack bool, stored renderedTree) error {
	return func(fellBack bool, stored renderedTree) error {
		from := *start
		*start = editBatch{}
		if !fellBack {
			return nil
		}
		restated, err := storedOutcome(*outcome, from, stored)
		if err != nil {
			return err
		}
		*outcome = restated
		return nil
	}
}

func storedOutcome(outcome EditOutcome, start editBatch, stored renderedTree) (EditOutcome, error) {
	token, err := nodeToken(stored.tree)
	if err != nil {
		return EditOutcome{}, err
	}
	outcome.Token, outcome.Changed, outcome.Written = token, token != start.before, ""
	if outcome.Changed {
		outcome.Written = start.readBack(stored.tree, stored.markdown, stored.offsets)
	}
	return outcome, nil
}

// check-to-apply window. An edit whose precondition names only the count of deletes the caller
// made it at is unconditional; at another count than the document's it is refused
// (withCallerContent, forkLive). An edit whose live state would pass the decode cap, because of
// the items the document's earlier versions deleted, is stored as a fresh history of the document
// while no room of it may be open (batchWrite.options, rebuildUpload), and is refused otherwise, as
// the decode cap's ErrDocumentTooLarge, which the route serves as the edit's own refusal
func (s *Service) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (EditOutcome, error) {
	ctx = withCallerContent(ctx, s.safeDeleteHooks, precondition)
	tx, joined := txFromContext(ctx)
	if !joined {
		return EditOutcome{}, errUnjoined
	}
	if !precondition.ChecksContent() {
		return s.applyOpsUnconditional(ctx, artifactID, ops, actor)
	}
	if _, err := s.joinLiveWrite(ctx, ledgerFrom(ctx), artifactID); err != nil {
		return EditOutcome{}, err
	}
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		return EditOutcome{}, err
	}
	if len(ops) == 0 {
		tree, err := s.answerTree(ctx, artifactID)
		if err != nil {
			return EditOutcome{}, err
		}
		token, err := checkEditPrecondition(tree, *precondition)
		if err != nil {
			return EditOutcome{}, err
		}
		return EditOutcome{Token: token}, nil
	}
	var (
		err       error
		outcome   EditOutcome
		started   editBatch
		snapshots []tableAnchorSnapshot
	)
	if hasTableAnchorMutation(ops) {
		snapshots, err = s.prevalidateLiveOperations(ctx, tx, artifactID, ops, precondition, actor)
		if err != nil {
			return EditOutcome{}, fmt.Errorf("prevalidate live document operations: %w", err)
		}
	}
	if err := checkTableAnchorRows(ctx, tx, artifactID, snapshots); err != nil {
		return EditOutcome{}, err
	}
	write := batchWrite{ops: ops, precondition: precondition}
	opts := write.options()
	opts.stored = restateOutcome(&outcome, &started)
	err = s.applyLiveOperation(ctx, artifactID, actor, opts, func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
		fragment := doc.GetXmlFragment(fragmentName)
		since := authoredClock(ctx, artifactID, doc)
		var mutationErr error
		transact(func(transaction *crdt.Transaction) {
			start, err := editTree(current, func() (*pmdoc.Node, error) { return treeOfTransaction(transaction, fragment) })
			if err != nil {
				mutationErr = err
				return
			}
			tree := start.node
			before, err := checkEditPrecondition(tree, *precondition)
			if err != nil {
				mutationErr = adviseRemovedPreconditionBlock(start, ops, err)
				return
			}
			if expected := reviewedDocument(ctx); expected != "" && expected != before {
				mutationErr = reviewedDocumentChanged(expected, before)
				return
			}
			if len(snapshots) > 0 {
				if err := verifyTableAnchorSnapshots(tree, ops, snapshots, before); err != nil {
					mutationErr = err
					return
				}
			}
			stamped := stampAskBlockIDs(tree)
			if write.batch, err = applyBatch(start, ops, nil, before); err != nil {
				mutationErr = err
				return
			}
			unguarded, err := requirePreconditionCoverage(start, ops, *precondition, before)
			if err != nil {
				mutationErr = err
				return
			}
			if outcome, write.valid, write.written, mutationErr = s.finishBatch(ctx, artifactID, write.batch, len(ops), dropperOf(ctx, actor)); mutationErr != nil {
				return
			}
			outcome.UnguardedBlocks = unguarded
			started = write.batch
			mutationErr = recordInsertedText(ctx, artifactID, "", false, fragment, since, write.batch.writes, func() error {
				if err := pmdoc.UpdateDocument(transaction, fragment, write.valid, tree); err != nil {
					return err
				}
				s.registerStampedAskBlocks(ctx, artifactID, stamped)
				return nil
			})
		})
		if mutationErr != nil {
			return mutationErr
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, websocket.ErrNoChanges) {
			return outcome, nil
		}
		err = invalidBlockPointerOp(err)
		if isEditRefusal(err) {
			return EditOutcome{}, err
		}
		return EditOutcome{}, fmt.Errorf("apply live document operations: %w", err)
	}
	return outcome, nil
}

type batchWrite struct {
	ops          []model.EditOp
	batch        editBatch
	valid        pmdoc.ValidDocument
	written      renderedTree
	precondition *model.EditPrecondition
}

func (w *batchWrite) options() liveWriteOptions {
	return liveWriteOptions{rendered: &w.written, refuse: w, capRebuild: capRebuildEdit}
}

func (w *batchWrite) judgeStored(beforeValid bool, previous string, after *pmdoc.Node, markdown string) ([]pmdoc.StoredMisread, error) {
	var before *pmdoc.Node
	if beforeValid {
		before = w.batch.beforeTree
	}
	verdict, err := pmdoc.RefuseMisreadStored(before, previous, after, markdown)
	if err != nil {
		return nil, err
	}
	if verdict.Refusal != nil {
		return nil, w.batch.storedRefusal(w.ops, w.valid, verdict)
	}
	return verdict.Excused, nil
}

func (s *Service) finishBatch(ctx context.Context, artifactID string, batch editBatch, ops int, by dropper) (EditOutcome, pmdoc.ValidDocument, renderedTree, error) {
	var err error
	batch, err = settleBatchTree(batch)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
	}
	next := batch.tree
	if dropped := droppedAskBlocks(batch.beforeTree, next); len(dropped) > 0 {
		if err := s.refuseBatchDroppedAskBlocks(ctx, artifactID, dropped, next, by, true); err != nil {
			return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
		}
	}
	outcome, written, err := batch.outcome(ops)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
	}
	if !outcome.Changed {
		return outcome, written, renderedTree{}, nil
	}
	markdown, offsets, layout, err := documentRenderingValidWithLayout(written)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
	}
	outcome.Written = batch.readBack(written.Node(), markdown, offsets)
	return outcome, written, renderedTree{tree: written.Node(), markdown: markdown, offsets: offsets, layout: layout}, nil
}

func (s *Service) applyOpsUnconditional(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor) (EditOutcome, error) {
	if len(ops) == 0 {
		token, err := s.currentToken(ctx, artifactID)
		if err != nil {
			return EditOutcome{}, err
		}
		return EditOutcome{Token: token}, nil
	}
	var outcome EditOutcome
	var started editBatch
	write := batchWrite{ops: ops}
	opts := write.options()
	opts.stored = restateOutcome(&outcome, &started)
	err := s.applyLiveOperation(ctx, artifactID, actor, opts, func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
		fragment := doc.GetXmlFragment(fragmentName)
		since := authoredClock(ctx, artifactID, doc)
		start, err := editTree(current, func() (*pmdoc.Node, error) { return treeOf(doc) })
		if err != nil {
			return err
		}
		tree := start.node
		stamped := stampAskBlockIDs(tree)
		if write.batch, err = s.applyOperations(ctx, artifactID, start, ops); err != nil {
			return err
		}
		if outcome, write.valid, write.written, err = s.finishBatch(ctx, artifactID, write.batch, len(ops), dropperOf(ctx, actor)); err != nil {
			return err
		}
		started = write.batch
		return recordInsertedText(ctx, artifactID, "", false, fragment, since, write.batch.writes, func() error {
			var updateErr error
			transact(func(transaction *crdt.Transaction) {
				if updateErr = pmdoc.UpdateDocument(transaction, fragment, write.valid, tree); updateErr != nil {
					return
				}
				s.registerStampedAskBlocks(ctx, artifactID, stamped)
			})
			return updateErr
		})
	})
	if err != nil {
		if errors.Is(err, websocket.ErrNoChanges) {
			return outcome, nil
		}
		err = invalidBlockPointerOp(err)
		if isEditRefusal(err) {
			return EditOutcome{}, err
		}
		return EditOutcome{}, fmt.Errorf("apply live document operations: %w", err)
	}
	return outcome, nil
}

func startTree(current pmdoc.ValidDocument, doc *crdt.Doc) (pmdoc.ValidDocument, error) {
	if current.Node() != nil {
		return current, nil
	}
	return treeOfUnshared(doc)
}

func editTree(current pmdoc.ValidDocument, read func() (*pmdoc.Node, error)) (*batchTree, error) {
	if current.Node() != nil && pmdoc.BlockIDRepairCount(current.Node()) == 0 {
		return validatedBatchTree(current), nil
	}
	tree, err := read()
	if err != nil {
		return nil, err
	}
	return newBatchTree(tree), nil
}

// kept for one release: roll-window-attributes
// kept for one release: stored-ask-state
func (s *Service) KeepAskBlockInStep(ctx context.Context, ask model.Ask, actor model.Actor) error {
	if ask.BlockID == nil {
		return nil
	}
	if ask.BlockArtifactID == nil {
		return fmt.Errorf("ask %q has block id without block artifact", ask.ID)
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	retired, err := retiredUnderOwnerLock(ctx, tx, *ask.BlockArtifactID)
	if err != nil || retired {
		return err
	}
	twoBuilds, err := anotherBuildServes(ctx, tx)
	if err != nil {
		return err
	}
	keep := fleetAskAttributes(twoBuilds, ask, "")
	err = s.applyLive(ctx, *ask.BlockArtifactID, actor, func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error {
		valid, err := startTree(current, doc)
		if err != nil {
			return err
		}
		tree := valid.Node()
		var block *pmdoc.Node
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.ID() == *ask.BlockID {
				block = node
			}
			return block == nil
		})
		if block == nil || !pmdoc.TypeWaitsOnPerson(block.Type) {
			return nil
		}
		kept := attributesOf(block)
		if !keep(kept) {
			return nil
		}
		if holdsAnswerWords(kept) {
			room, err := answerHasRoom(tree, block, kept.Attrs)
			if err != nil {
				return err
			}
			if !room {
				s.log().Warn("dispatch: an answer is left out of its block", "room", *ask.BlockArtifactID, "block", *ask.BlockID, "ask", ask.ID)
				kept = attributesOf(block)
				if !rollWindowAskAttributesWithheld(ask, "")(kept) {
					return nil
				}
			}
		}
		names := pmdoc.ServerAttributesInMarkdown(kept.Type)
		attributes := make(pmdoc.BlockValues, len(names))
		for _, name := range names {
			attributes[name] = kept.Attrs.Block[name]
		}
		next, err := pmdoc.SetBlockAttributes(tree, *ask.BlockID, attributes)
		if err != nil {
			return err
		}
		fragment := doc.GetXmlFragment(fragmentName)
		var updateErr error
		transact(func(transaction *crdt.Transaction) {
			updateErr = pmdoc.Update(transaction, fragment, next)
		})
		return updateErr
	})
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return wrapUnlessTooLarge(err, "keep an ask block in step with its ask")
	}
	return nil
}

func (s *Service) NamedVersion(ctx context.Context, artifactID, summary string, actor model.Actor) (VersionResult, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return VersionResult{}, errUnjoined
	}
	owner, open, err := lockArtifactOwner(ctx, tx, artifactID)
	if err != nil {
		return VersionResult{}, err
	}
	if err := s.retiredWriteRefusal(ctx, tx, artifactID, owner); err != nil {
		return VersionResult{}, err
	}
	if !open {
		return VersionResult{}, ErrIssueClosed
	}
	rendered, capture, err := s.captureRepairedTextAndAuthors(ctx, artifactID, &actor)
	if err != nil {
		return VersionResult{}, err
	}
	if err := holdRoomRemovals(ctx, tx, artifactID, roomReadTree(ctx, artifactID, rendered.tree), capture.roomAuthors()); err != nil {
		return VersionResult{}, err
	}
	result, err := s.writeVersionTx(ctx, tx, artifactID, rendered, actor, &versionWrite{
		named:            true,
		summary:          new(summary),
		authors:          actorSlice(capture.authors),
		capture:          &capture,
		docUpdateVersion: rendered.head,
	})
	if err != nil {
		return VersionResult{}, err
	}
	if err := s.recordEditNotice(ctx, tx, artifactID, result.version.Number, actorSlice(capture.authors), capture.latest); err != nil {
		return VersionResult{}, err
	}
	return VersionResult{Version: result.version, Wrote: true, Changes: result.changes, Blocks: result.blocks}, nil
}

func (s *Service) serviceTransact(transact func(func(*crdt.Transaction))) (wrapped func(func(*crdt.Transaction)), release func()) {
	var origin any
	wrapped = func(inner func(*crdt.Transaction)) {
		transact(func(txn *crdt.Transaction) {
			if origin == nil {
				origin = txn.Origin
				s.serviceOrigins.Store(origin, struct{}{})
			}
			if s.inServiceTransaction != nil {
				s.inServiceTransaction(txn)
			}
			inner(txn)
		})
	}
	release = func() {
		if origin != nil {
			s.serviceOrigins.Delete(origin)
		}
	}
	return wrapped, release
}

func stampAskBlockIDs(tree *pmdoc.Node) []stampedAsk {
	before := askBlockOrder(tree)
	pmdoc.EnsureBlockIDs(tree)
	if len(before) == 0 {
		return nil
	}
	return stampedAskBlocks(before, askBlockOrder(tree))
}

func (s *Service) registerStampedAskBlocks(ctx context.Context, room string, stamped []stampedAsk) {
	if len(stamped) == 0 {
		return
	}
	write := joinedLiveWrite(ctx, room)
	renamed := make(map[string]struct{}, len(stamped))
	for _, ask := range stamped {
		renamed[ask.minted] = struct{}{}
	}
	mergeInto(&write.renamedAskBlockIDs, renamed)

	state := s.lockState(room)
	carried := state.carriedAskAuthors(stamped)
	s.unlockState(room, state)
	mergeInto(&write.carriedAskAuthors, carried)
}

func (s *Service) captureRepairedTextAndAuthors(ctx context.Context, room string, actor *model.Actor) (renderedTree, authorCapture, error) {
	if err := s.repairUnjoinedEmailLinks(ctx, room); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	rendered, capture, err := s.captureLiveTextAndAuthors(ctx, room, actor)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	repaired, err := s.repairJoinedEmailLinks(ctx, room, rendered.tree)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if repaired {
		return s.captureLiveTextAndAuthors(ctx, room, actor)
	}
	return rendered, capture, nil
}

func (s *Service) captureLiveTextAndAuthors(ctx context.Context, room string, actor *model.Actor) (renderedTree, authorCapture, error) {
	tx, _ := txFromContext(ctx)
	if write := joinedLiveWrite(ctx, room); write != nil {
		return s.captureWrite(ctx, tx, room, write, actor)
	}
	if _, err := s.joinRead(ctx, room); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := s.warmLiveDocument(ctx, room); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if s.afterReadWarm != nil {
		s.afterReadWarm(room)
	}
	head, deletes, err := headUnderDocumentLock(ctx, tx, room)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	state := s.lockState(room)
	through := state.creditSeq.Load()
	s.unlockState(room, state)
	if s.afterCaptureAuthorsTake != nil {
		s.afterCaptureAuthorsTake(room)
	}
	fromStore, err := s.closedIssueCommentAnchor(ctx, tx, room)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	var read []byte
	var point roomPoint
	if !fromStore {
		var readErr error
		err = s.srv.Apply(ctx, room, func(live *crdt.Doc, _ func(func(*crdt.Transaction))) {
			if s.closeStaleRoom(room, s.instanceOf(live), deletes) {
				fromStore = true
				return
			}
			if cursor := s.cursorOf(live); cursor != nil && (cursor.heldThrough() != head || cursor.droppedRefusal()) {
				fromStore = true
				return
			}
			read, point, _, readErr = s.readPoint(room, live)
			if readErr == nil && point.cursor.droppedRefusal() {
				read, point, fromStore = nil, roomPoint{}, true
			}
		})
		if readErr != nil {
			return renderedTree{}, authorCapture{}, readErr
		}
		if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
			return renderedTree{}, authorCapture{}, fmt.Errorf("warm live document: %w", err)
		}
	}
	var tree *pmdoc.Node
	if fromStore {
		tree, err = s.storedTree(ctx, room)
	} else if err = ledgerFrom(ctx).flushThrough(ctx, tx, room, point); err == nil {
		tree, err = stateTree(read)
	}
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	stored, err := transactionHead(ctx, tx, room)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	bound := s.readCreditBound(ctx, room, through, point)
	capture, err := s.capturePendingAuthors(ctx, tx, room, nil, actor, bound)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if fromStore {
		capture = capture.withoutInflight(actor)
	}
	if tree, err = storableVersionTree(ctx, tx, room, tree); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	markdown, offsets, err := documentMarkdownWithOffsets(tree)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	rendered := renderedTree{tree: tree, markdown: markdown, offsets: offsets, head: &stored}
	if fromStore {
		if rendered, err = versionedEmailLinks(rendered); err != nil {
			return renderedTree{}, authorCapture{}, err
		}
	}
	return rendered, capture, nil
}

func storableVersionTree(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node) (*pmdoc.Node, error) {
	// kept for one release: roll-window-attributes
	if !holdsStoredAskAttribute(tree) {
		return tree, nil
	}
	// kept for one release: roll-window-attributes
	if twoBuilds, err := anotherBuildServes(ctx, tx); err != nil || twoBuilds {
		return tree, err
	}
	// kept for one release: stored-ask-state
	withAsk, err := keptAskBlocks(ctx, tx, artifactID, tree)
	if err != nil {
		return tree, err
	}
	return withAskBlocks(tree, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
		taken := attributesOf(node)
		strip := withoutStoredAskAttributes
		// kept for one release: stored-ask-state
		if withAsk[node.ID()] {
			strip = withoutUnkeptAskAttributes
		}
		if !strip(taken) {
			return node, false
		}
		copied := *node
		copied.Attrs = taken.Attrs
		return &copied, true
	}), nil
}

// kept for one release: roll-window-attributes
func holdsStoredAskAttribute(tree *pmdoc.Node) bool {
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		held = pmdoc.TypeWaitsOnPerson(node.Type) && slices.ContainsFunc(pmdoc.ServerAttributesInMarkdown(node.Type), func(name string) bool {
			_, present := node.Attrs.Block[name]
			return present
		})
		return !held
	})
	return held
}

// kept for one release: stored-ask-state
func keptAskBlocks(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node) (map[string]bool, error) {
	kept := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		kept = pmdoc.TypeWaitsOnPerson(node.Type) && holdsKeptAskAttribute(node)
		return !kept
	})
	if !kept {
		return nil, nil
	}
	return askBlocksWithAnAsk(ctx, tx, artifactID, tree)
}

func (s *Service) captureWrite(ctx context.Context, tx pgx.Tx, room string, write *liveWrite, actor *model.Actor) (renderedTree, authorCapture, error) {
	fork, err := s.forkLive(ctx, write)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := ledgerFrom(ctx).flushThrough(ctx, tx, room, write.point); err != nil {
		return renderedTree{}, authorCapture{}, fmt.Errorf("store the room's updates ahead of a version: %w", err)
	}
	bound := s.readCreditBound(ctx, room, write.forkSeq, write.point)
	capture, err := s.capturePendingAuthors(ctx, tx, room, write, actor, bound)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := s.refuseLostWrite(ctx, room, write, actor); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if s.afterCaptureFork != nil {
		s.afterCaptureFork(room)
	}
	if write.cold {
		capture = capture.withoutInflight(actor)
	}
	if rendering, reused := s.reuseRendering(write, fork, "capture"); reused {
		tree, err := storableVersionTree(ctx, tx, room, rendering.tree)
		if err != nil || tree == rendering.tree {
			return rendering, capture, err
		}
		markdown, offsets, err := documentMarkdownWithOffsets(tree)
		if err != nil {
			return renderedTree{}, authorCapture{}, err
		}
		return renderedTree{tree: tree, markdown: markdown, offsets: offsets}, capture, nil
	}
	valid, err := s.readForkTree(fork)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	tree, err := storableVersionTree(ctx, tx, room, valid.Node())
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	markdown, offsets, err := documentMarkdownWithOffsets(tree)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	return renderedTree{tree: tree, markdown: markdown, offsets: offsets}, capture, nil
}

func (s *Service) storedTree(ctx context.Context, artifactID string) (*pmdoc.Node, error) {
	return s.storedWithUpdates(ctx, artifactID, nil)
}

func (s *Service) storedWithUpdates(ctx context.Context, artifactID string, unstored []byte) (*pmdoc.Node, error) {
	loaded, err := s.persistence.LoadDocument(ctx, artifactID)
	if err != nil {
		if errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	doc := loaded.Doc
	if doc == nil {
		doc = newDocumentCopy()
	}
	if len(unstored) > 0 {
		if err := crdt.ApplyUpdateV1(doc, unstored, nil); err != nil {
			return nil, fmt.Errorf("%w: merge a room's not-yet-stored updates into the stored document: %w", ErrServiceUnavailable, err)
		}
	}
	return treeOf(doc)
}

type latestVersionRow struct {
	model.Version
	markdown         string
	docUpdateVersion int64
	rendererVersion  *int
	schemaVersion    int
	taskRunStarts    map[string]int
}

func (v latestVersionRow) holds(rendering string) bool {
	return holdsRendering(v.markdown, v.rendererVersion, v.schemaVersion, rendering)
}

func (v latestVersionRow) stored() versions.Stored {
	return versions.Stored{Number: v.Number, Text: v.markdown, RendererVersion: v.rendererVersion, SchemaVersion: v.schemaVersion}
}

func VersionOf(metadata versions.Metadata) (model.Version, error) {
	version := model.Version{
		Number:    metadata.Number,
		Named:     metadata.Named,
		Summary:   metadata.Summary,
		CreatedAt: metadata.CreatedAt,
		Size:      metadata.Size,
		MIME:      metadata.MIME,
		SHA256:    metadata.SHA256,
	}
	if err := json.Unmarshal(metadata.Authors, &version.Authors); err != nil {
		return model.Version{}, fmt.Errorf("decode version authors: %w", err)
	}
	return version, nil
}

func latestVersion(ctx context.Context, tx pgx.Tx, artifactID string) (latestVersionRow, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if pending, queued := ledger.latest[artifactID]; queued {
			return pending, nil
		}
	}
	metadata, stored, docUpdateVersion, err := versions.Newest(ctx, tx, artifactID)
	if err != nil {
		return latestVersionRow{}, fmt.Errorf("read latest document version: %w", err)
	}
	version, err := VersionOf(metadata)
	if err != nil {
		return latestVersionRow{}, fmt.Errorf("read latest document version: %w", err)
	}
	if stored.File {
		return latestVersionRow{}, fmt.Errorf("read latest document version: version %d of %s stores a file, which holds no document text", stored.Number, artifactID)
	}
	return latestVersionRow{
		Version:          version,
		markdown:         stored.Text,
		docUpdateVersion: docUpdateVersion,
		rendererVersion:  stored.RendererVersion,
		schemaVersion:    stored.SchemaVersion,
	}, nil
}

func contentChangedSinceVersion(ctx context.Context, tx pgx.Tx, artifactID string, cursor int64) (bool, error) {
	pending := pendingRoomOf(ctx, tx, artifactID)
	var ceiling *int64
	if pending != nil {
		if pending.changed {
			return true, nil
		}
		ceiling = pending.recovered
	}
	var changed bool
	if err := tx.QueryRow(ctx, `
		select exists(
			select 1 from doc_updates
			where artifact_id = $1 and version > $2 and content_changed
			  and ($3::bigint is null or version <= $3)
		)
	`, artifactID, cursor, ceiling).Scan(&changed); err != nil {
		return false, fmt.Errorf("check content updates since version: %w", err)
	}
	return changed, nil
}

type versionWriteResult struct {
	version model.Version
	changes model.ReferenceChanges
	blocks  graphstore.Uncaused
}

type renderedTree struct {
	tree     *pmdoc.Node
	markdown string
	offsets  []pmdoc.BlockOffset
	layout   *pmdoc.Layout
	head     *int64
}

func (s *Service) writeVersionTx(ctx context.Context, tx pgx.Tx, artifactID string, rendered renderedTree, actor model.Actor, spec *versionWrite) (versionWriteResult, error) {
	markdown, tree := rendered.markdown, rendered.tree
	if spec == nil {
		return versionWriteResult{}, s.refreshAnchors(ctx, tx, artifactID, tree, actor)
	}

	version, err := queueVersionInsert(ctx, tx, artifactID, markdown, spec.authors, spec.named, spec.summary, spec.docUpdateVersion, renderStampOf(s.logger, artifactID, tree), pmdoc.DocumentSince(tree))
	if err != nil {
		return versionWriteResult{}, err
	}
	if err := RecordTaskProgress(ctx, tx, artifactID, tree); err != nil {
		return versionWriteResult{}, err
	}
	changes, blocks, err := s.indexDocument(ctx, tx, artifactID, version.Number, version.CreatedAt, markdown, rendered, spec.settled, spec.deferBlockIndex)
	if err != nil {
		return versionWriteResult{}, err
	}
	if !spec.closedIssue {
		if err := moveApprovalAsk(ctx, tx, s.events, artifactID, version, versions.Stored{Text: markdown}, tree, actor, spec.keptEditor, spec.settlement, s.origins); err != nil {
			return versionWriteResult{}, err
		}
		if err := s.carryApproval(ctx, tx, artifactID, version, rendered, spec.steps, eventSink(ctx)); err != nil {
			return versionWriteResult{}, err
		}
	}
	if live := joinedLiveWrite(ctx, artifactID); live == nil || live.anchorsTree != tree {
		if err := s.refreshAnchors(ctx, tx, artifactID, tree, actor); err != nil {
			return versionWriteResult{}, err
		}
	}
	if spec.capture != nil {
		if ledger := ledgerFrom(ctx); ledger != nil && ledger.tx == tx {
			ledger.recordVersion(artifactID, version, *spec.capture)
		}
	}
	return versionWriteResult{version: version, changes: changes, blocks: blocks}, nil
}

func queueVersionInsert(ctx context.Context, tx pgx.Tx, artifactID, markdown string, authors []model.Actor, named bool, summary *string, docUpdateVersion *int64, stamp RenderStamp, schemaVersion int) (model.Version, error) {
	number, createdAt, err := versionSlot(ctx, tx, artifactID)
	if err != nil {
		return model.Version{}, err
	}
	var cursor int64
	if docUpdateVersion != nil {
		cursor = *docUpdateVersion
	} else if cursor, err = transactionHead(ctx, tx, artifactID); err != nil {
		return model.Version{}, err
	}
	ledger := queueFor(ctx, tx)
	var pending *map[string]int
	if ledger != nil {
		if previous, ok := ledger.latest[artifactID]; ok && previous.Number == number-1 {
			pending = &previous.taskRunStarts
		}
	}
	starts, err := versions.TaskRunStartsForWrite(ctx, tx, artifactID, number, markdown, pending)
	if err != nil {
		return model.Version{}, fmt.Errorf("read task run starts for document %s version %d: %w", artifactID, number, err)
	}
	version, insert, err := versionInsert(artifactID, markdown, authors, number, createdAt, named, summary, cursor, stamp, schemaVersion, starts)
	if err != nil {
		return model.Version{}, err
	}
	if err := write(ctx, tx, insert); err != nil {
		return model.Version{}, err
	}
	if ledger != nil {
		ledger.queuedVersion(artifactID, latestVersionRow{
			Version: version, markdown: markdown, docUpdateVersion: cursor, rendererVersion: stamp.Renderer,
			schemaVersion: schemaVersion, taskRunStarts: starts,
		})
	}
	return version, nil
}

func versionInsert(artifactID, markdown string, authors []model.Actor, number int, createdAt time.Time, named bool, summary *string, docUpdateVersion int64, stamp RenderStamp, schemaVersion int, taskRunStarts map[string]int) (model.Version, WriteStep, error) {
	encodedAuthors, err := json.Marshal(authors)
	if err != nil {
		return model.Version{}, nil, fmt.Errorf("encode document version authors: %w", err)
	}
	size := len(markdown)
	version := model.Version{Number: number, Named: named, Summary: summary, CreatedAt: createdAt, Size: &size}
	if err := json.Unmarshal(encodedAuthors, &version.Authors); err != nil {
		return model.Version{}, nil, fmt.Errorf("decode document version authors: %w", err)
	}
	statement, args, err := versions.Insert(versions.InsertParams{
		With:          RenderStampHead,
		Columns:       `artifact_id, number, authors, named, summary, doc_update_version, created_at, ` + RenderStampColumns,
		Values:        `$1, $2, $3, $4, $5, $6, $7, ` + RenderStampValues + `, $8, $9`,
		Args:          []any{artifactID, number, encodedAuthors, named, summary, docUpdateVersion, createdAt, stamp.Token, stamp.Renderer},
		Markdown:      markdown,
		SchemaVersion: schemaVersion,
		TaskRunStarts: taskRunStarts,
	})
	if err != nil {
		return model.Version{}, nil, fmt.Errorf("write document version %d of %s: %w", number, artifactID, err)
	}
	return version, func(b *store.WriteBatch) error {
		restore := b.QueueStatementTimeout(versionInsertStatementTimeout)
		b.Queue("write document version", statement, args...)
		restore()
		return nil
	}, nil
}

const versionInsertStatementTimeout = 150 * time.Second

func versionSlot(ctx context.Context, tx pgx.Tx, artifactID string) (int, time.Time, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		return ledger.NextVersion(ctx, artifactID)
	}
	latest, at, err := latestStoredVersion(ctx, tx, artifactID)
	if err != nil {
		return 0, time.Time{}, err
	}
	return latest + 1, at, nil
}

func latestStoredVersion(ctx context.Context, q store.Queryer, artifactID string) (int, time.Time, error) {
	var number int
	var at time.Time
	if err := q.QueryRow(ctx, `
		select coalesce(max(number), 0), now() from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&number, &at); err != nil {
		return 0, time.Time{}, fmt.Errorf("number the document's next version: %w", err)
	}
	return number, at, nil
}

func actorKey(actor model.Actor) string {
	return actor.Kind + "\x00" + actor.ID
}

func mergeAuthor(authors map[string]model.Actor, actor model.Actor) {
	key := actorKey(actor)
	if held, merged := authors[key]; merged {
		actor.Proven = actor.Proven && held.Proven
	}
	authors[key] = actor
}

func mergeAuthors(authors, from map[string]model.Actor) {
	for _, actor := range from {
		mergeAuthor(authors, actor)
	}
}

func actorSlice(actors map[string]model.Actor) []model.Actor {
	keys := make([]string, 0, len(actors))
	for key := range actors {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]model.Actor, 0, len(keys))
	for _, key := range keys {
		result = append(result, actors[key])
	}
	return result
}

type reviewedDocumentKey struct{}

// WithReviewedDocument binds a command write to the document displayed for approval.
// ApplyOps and MarkQuote compare the token on their actual write fork.
func WithReviewedDocument(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, reviewedDocumentKey{}, token)
}

func reviewedDocument(ctx context.Context) string {
	token, _ := ctx.Value(reviewedDocumentKey{}).(string)
	return token
}

func reviewedDocumentChanged(expected, current string) error {
	return &ErrPreconditionFailed{
		CurrentDocument: current,
		Mismatches: []model.EditPreconditionMismatch{{
			Scope: "document", Expected: expected, Current: &current,
		}},
	}
}

func checkReviewedDocument(ctx context.Context, tree pmdoc.ValidDocument) error {
	expected := reviewedDocument(ctx)
	if expected == "" {
		return nil
	}
	current, err := validToken(tree)
	if err != nil {
		return err
	}
	if current != expected {
		return reviewedDocumentChanged(expected, current)
	}
	return nil
}

// PreviewEdit runs the same structural operations and guard checks as ApplyOps
// on a read-only tree. It returns the canonical before and proposed renderings.
func (s *Service) PreviewEdit(ctx context.Context, artifactID string, ops []model.EditOp, base model.EditPrecondition) (before, after, token string, err error) {
	tree, _, err := s.loadTree(ctx, artifactID)
	if err != nil {
		return "", "", "", err
	}
	if tree == nil {
		return "", "", "", &ErrInvalidOp{Field: "ops", Reason: "the document has no live content"}
	}
	token, err = checkEditPrecondition(tree, base)
	if err != nil {
		return "", "", "", err
	}
	start := newBatchTree(tree)
	batch, err := applyBatch(start, ops, nil, token)
	if err != nil {
		return "", "", "", err
	}
	if _, err := requirePreconditionCoverage(start, ops, base, token); err != nil {
		return "", "", "", err
	}
	batch, err = settleBatchTree(batch)
	if err != nil {
		return "", "", "", err
	}
	before, err = renderTree(tree)
	if err != nil {
		return "", "", "", err
	}
	after, err = renderTree(batch.tree)
	return before, after, token, err
}

// PreviewSuggestion resolves the quote and uses Accept's splice on a read-only
// tree. The mark and replacement are not written.
func (s *Service) PreviewSuggestion(ctx context.Context, artifactID, quote, replacement string, occurrence *int) (before, after, token string, err error) {
	tree, _, err := s.loadTree(ctx, artifactID)
	if err != nil {
		return "", "", "", err
	}
	if tree == nil {
		return "", "", "", &ErrInvalidOp{Field: "quote", Reason: "the document has no live content"}
	}
	valid, err := pmdoc.ValidateDocument(tree, "EncodeTokenJSON")
	if err != nil {
		return "", "", "", err
	}
	match, err := pmdoc.FindQuote(tree, quote, occurrence, nil)
	if err != nil {
		return "", "", "", err
	}
	next, err := acceptedSuggestionTree(valid, match, "", pmdoc.LineFeeds(replacement))
	if err != nil {
		return "", "", "", err
	}
	token, err = validToken(valid)
	if err != nil {
		return "", "", "", err
	}
	before, err = renderTree(tree)
	if err != nil {
		return "", "", "", err
	}
	after, err = renderTree(next)
	return before, after, token, err
}
