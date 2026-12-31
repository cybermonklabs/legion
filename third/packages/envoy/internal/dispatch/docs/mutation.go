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

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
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
	removals         func(tree *pmdoc.Node) error
	deferBlockIndex  bool
	keptEditor       *model.Actor
	staged           *stagedVersion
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
	doc        *crdt.Doc
	read       forkReadMark
	spec       speculation
	updates    [][]byte
	recorded   bool
	touched    operationTouch
	panicked   bool
	margin     bool
	capRebuild capRebuildKind
	// kept for one release: decisions-step
	decisionsStep  bool
	decidedComment string
	settles        bool
	logger         *slog.Logger
	loss           *lossCheck
	authored       *lossCheck
}

func (s *Service) openLiveOperation(ctx context.Context, artifactID string) (liveOperation, error) {
	if s.shuttingDown(artifactID) {
		return liveOperation{}, ErrServiceUnavailable
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return liveOperation{}, errUnjoined
	}
	write, err := s.joinLiveWrite(ctx, ledgerFrom(ctx), artifactID)
	if err != nil {
		return liveOperation{}, err
	}
	return s.operationOn(ctx, tx, write)
}

func (s *Service) operationOn(ctx context.Context, tx pgx.Tx, write *liveWrite) (liveOperation, error) {
	doc, err := s.writeDocument(ctx, write)
	if err != nil {
		return liveOperation{}, err
	}
	return liveOperation{tx: tx, write: write, doc: doc, read: write.forkRead, logger: s.logger, loss: write.loss, authored: write.loss}, nil
}

func (op *liveOperation) abandon() {
	if !op.recorded && op.write.loss != op.authored {
		op.write.loss = op.loss
	}
	if !op.panicked && (op.recorded || len(op.updates) == 0) {
		return
	}
	op.write.addedAskBlockIDs, op.write.renamedAskBlockIDs, op.write.carriedAskAuthors = nil, nil, nil
	op.write.abandoned(op.panicked)
}

func (op *liveOperation) change(ctx context.Context, s *Service, mutate func(txn *crdt.Transaction) error) (err error) {
	defer recoverMutation(op.logger, op.write.artifactID, &err, &op.panicked)
	doc, update, read, err := s.speculateWrite(ctx, op.write, op.doc, func(txn *crdt.Transaction) error {
		if err := keepOwnDeletionsOut(ctx, op.write, txn.GetXmlFragment(fragmentName), func() error {
			err := mutate(txn)
			op.authored = lossAtStep(ledgerFrom(ctx), op.write)
			return err
		}); err != nil {
			return err
		}
		if hook := s.afterSpeculativeMutation.Load(); hook != nil && *hook != nil {
			(*hook)()
		}
		return nil
	}, op.updates...)
	if err != nil {
		return err
	}
	op.doc, op.spec, op.read = doc, read, op.write.forkRead
	if update != nil {
		op.updates = append(op.updates, update)
	}
	return nil
}

func (op *liveOperation) readTree(ctx context.Context, s *Service) (pmdoc.ValidDocument, error) {
	var valid pmdoc.ValidDocument
	doc, _, _, err := s.speculateWrite(ctx, op.write, op.doc, func(txn *crdt.Transaction) (err error) {
		valid, err = s.readOperationTree(op.write, txn)
		return err
	}, op.updates...)
	if err != nil {
		return pmdoc.ValidDocument{}, err
	}
	op.doc = doc
	return valid, nil
}

func (s *Service) recordLiveOperation(ctx context.Context, op *liveOperation, actor model.Actor, rendered renderedTree, contentChanged bool, rendering publishedRendering) error {
	var update []byte
	var version persistence.Version
	if op.write.cold && !op.write.rebuilt && refuseUndecodable(op.spec) != nil {
		if err := s.foldPrivate(ctx, op); err != nil {
			return err
		}
	}
	if refusal := refuseUndecodable(op.spec); refusal != nil {
		// kept for one release: decisions-step
		if op.capRebuild == capRebuildNone && !op.decisionsStep {
			return refusal
		}
		var err error
		if update, version, err = s.rebuildUpload(ctx, op, rendered.tree); err != nil {
			return err
		}
		rendered.state = versionStateOf(op.doc)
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
		s.hooks.parkAfterFirstAppend(s.logger, op.write.artifactID)
	}
	if err := op.write.state.failure(); err != nil {
		s.log().Warn("dispatch: refuse a joined write on a failed document room",
			"room", op.write.artifactID, "error", LoggedError(err))
		return err
	}
	op.write.keepRendering(rendered)
	op.write.versionState = rendered.state
	priorUpdates := len(op.write.updates)
	op.write.updates = append(op.write.updates, update)
	if err := s.refreshAnchorsOf(ctx, op.tx, op.write.artifactID, rendered.sparseDocument(), actor, op.decidedComment, op.settles, false); err != nil {
		op.write.updates = op.write.updates[:priorUpdates]
		return fmt.Errorf("refresh transactional document anchors: %w", err)
	}
	op.write.anchorsTree, op.write.anchorsDocument = rendered.tree, rendered.document
	op.write.writesFragment = op.write.writesFragment || !op.margin
	op.write.versions = append(op.write.versions, version)
	op.write.renderings = append(op.write.renderings, rendering)
	op.write.foldTouched(op.touched)
	op.write.spec = op.spec
	op.recorded = true
	return nil
}

type liveMutation func(txn *crdt.Transaction, current pmdoc.ValidDocument) (pmdoc.ValidDocument, error)

func (s *Service) applyLive(ctx context.Context, artifactID string, actor model.Actor, mutate func(txn *crdt.Transaction, current pmdoc.ValidDocument) error) error {
	return s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{}, treeReadAgain(mutate))
}

func treeReadAgain(mutate func(txn *crdt.Transaction, current pmdoc.ValidDocument) error) liveMutation {
	return func(txn *crdt.Transaction, current pmdoc.ValidDocument) (pmdoc.ValidDocument, error) {
		return pmdoc.ValidDocument{}, mutate(txn, current)
	}
}

type liveWriteOptions struct {
	rendered   *renderedTree
	stamp      *RenderStamp
	capRebuild capRebuildKind
	// kept for one release: decisions-step
	decisionsStep  bool
	refuse         *batchWrite
	batch          func(*crdt.Transaction) (writtenOperation, error)
	outside        func(error) error
	decidedComment string
}

func (s *Service) applyLiveOperation(ctx context.Context, artifactID string, actor model.Actor, opts liveWriteOptions, mutate liveMutation) error {
	op, err := s.openLiveOperation(ctx, artifactID)
	if err != nil {
		return err
	}
	defer op.abandon()
	var totalsErr error
	if opts.batch != nil {
		op.write.batchLayout = nil
		defer func() { op.write.batchLayout, op.write.totals = nil, nil }()
		totalsErr = loadHeldTotals(ctx, artifactID, op.write)
	}
	op.capRebuild = opts.capRebuild
	// kept for one release: decisions-step
	op.decisionsStep = opts.decisionsStep
	op.decidedComment = opts.decidedComment
	again := false
	made, err := underDocumentSchema(ctx, artifactID, func() (writtenOperation, error) {
		if again {
			if err := s.reforkLiveOperation(ctx, &op); err != nil {
				return writtenOperation{}, err
			}
		}
		again = true
		if opts.batch != nil {
			return s.runLiveOperationBatch(ctx, &op, actor, opts, totalsErr)
		}
		return s.runLiveOperation(ctx, &op, actor, opts, mutate)
	})
	if err != nil {
		return err
	}
	if made.unchanged {
		return websocket.ErrNoChanges
	}
	if op.write.readTree == nil {
		op.write.readTree = made.readTree
		if made.readTree != nil {
			op.write.readAskBlocks = openAskBlockIDs(made.readTree)
		}
	}
	contentChanged, added := made.contentChanged, made.added
	if err := s.recordLiveOperation(ctx, &op, actor, made.rendered, contentChanged, made.rendering); err != nil {
		return err
	}
	s.logDroppedImageLinks(artifactID, made.rendered)
	s.logExcusedBlocks(artifactID, made.excused)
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

func (s *Service) runLiveOperationBatch(ctx context.Context, op *liveOperation, actor model.Actor, opts liveWriteOptions, totalsErr error) (writtenOperation, error) {
	for {
		var made writtenOperation
		err := op.change(ctx, s, func(txn *crdt.Transaction) error {
			var err error
			made, err = opts.batch(txn)
			return err
		})
		if opts.outside != nil {
			if err = opts.outside(err); err != nil {
				op.updates, op.authored = nil, op.loss
			}
		}
		if err != nil {
			return writtenOperation{}, s.qualifyPlacementRetries(ctx, op.tx, op.write.artifactID, opts.refuse.retryBefore, opts.refuse, actor, func() (string, error) {
				return opts.refuse.before, opts.refuse.unread
			}, func() (*crdt.Doc, error) { return s.writeStateDocument(op.write) }, err)
		}
		if totalsErr != nil {
			return writtenOperation{}, totalsErr
		}
		if len(op.updates) == 0 {
			made.unchanged = true
			return made, nil
		}
		if refuseUndecodable(op.spec) != nil && made.rendered.tree == nil {
			opts.refuse.whole = true
			if err := s.reforkLiveOperation(ctx, op); err != nil {
				return writtenOperation{}, err
			}
			continue
		}
		write := op.write
		write.nameAsTheRoomDoes(&made.touched)
		op.touched = made.touched
		if err := s.refuseStoredStateConflict(write, made.touched); err != nil {
			return writtenOperation{}, err
		}
		if s.afterLiveChange != nil {
			s.afterLiveChange()
		}
		if err := s.judgeBatch(ctx, write.artifactID, opts.refuse); err != nil {
			var tooLarge *renderingRefusal
			if !errors.As(err, &tooLarge) {
				return writtenOperation{}, err
			}
			if made.rendered.tree == nil {
				opts.refuse.whole = true
				if err := s.reforkLiveOperation(ctx, op); err != nil {
					return writtenOperation{}, err
				}
				continue
			}
			if err := s.dropBatchImageLinks(ctx, op, opts.refuse, err, &made); err != nil {
				return writtenOperation{}, err
			}
		}
		made.excused = opts.refuse.excused
		made.rendered.document.Rebase()
		if op.read.warm() {
			made.rendering = publishedRendering{forkReadMark: op.read, rendered: layoutRenderingWith(made.rendered.schema, made.rendered.markdown, made.rendered.offsets, made.rendered.layout), forkVector: op.spec.forkVector}
		}
		return made, nil
	}
}

func (s *Service) reforkLiveOperation(ctx context.Context, op *liveOperation) error {
	op.updates, op.panicked, op.touched = nil, false, operationTouch{}
	doc, err := s.writeDocument(ctx, op.write)
	if err != nil {
		return err
	}
	op.doc, op.read = doc, op.write.forkRead
	return nil
}

type liveStart struct {
	before   pmdoc.ValidDocument
	err      error
	markdown string
	known    *atomic.Uint64
	rendered bool
}

func (s *Service) liveStartOf(write *liveWrite, before pmdoc.ValidDocument, schema pmdoc.Schema, err error) *liveStart {
	start := &liveStart{before: before, err: err, rendered: err != nil}
	switch {
	case err != nil:
	case write.rendered != nil:
		if write.rendered.schema == schema {
			start.markdown, start.known = write.rendered.markdown, &s.renderPaths.beforeFromWrite
		}
	case write.pointRendering.madeUnder(schema):
		start.markdown, start.known = write.pointRendering.markdown, &s.renderPaths.beforeFromRoom
	}
	return start
}

func (start *liveStart) render(s *Service) error {
	if !start.rendered {
		if start.known != nil {
			start.known.Add(1)
		} else {
			start.markdown, start.err = documentMarkdownValid(start.before)
			s.renderPaths.beforeRendered.Add(1)
		}
		start.rendered = true
	}
	return start.err
}

func (s *Service) runLiveOperation(ctx context.Context, op *liveOperation, actor model.Actor, opts liveWriteOptions, mutate liveMutation) (writtenOperation, error) {
	write := op.write
	startSchema := pmdoc.ServedSchema()
	var before, tree pmdoc.ValidDocument
	var startErr error
	var idless idlessBlocks
	var state *versionState
	fragmentChanged := false
	mutateErr := op.change(ctx, s, func(txn *crdt.Transaction) error {
		before, startErr = s.readOperationTree(write, txn)
		if startErr != nil && !errors.Is(startErr, ErrDocOutsideSchema) {
			return startErr
		}
		fragment := txn.GetXmlFragment(fragmentName)
		idless = idlessTopLevel(fragment, before.Node())
		left, err := mutate(txn, before)
		if err != nil {
			return err
		}
		fragmentChanged = slices.Contains(txn.ChangedTypes(), crdt.SharedType(fragment))
		switch {
		case left.Node() != nil && !pmdoc.CarriesAMarkTwice(left.Node()):
		case len(txn.ChangedTypes()) == 0 && startErr == nil:
			left = before
		default:
			if left, err = s.readOperationTree(write, txn); err != nil {
				return err
			}
		}
		tree = left
		state = versionStateIn(txn)
		if opts.rendered != nil && opts.rendered.state != nil {
			state = opts.rendered.state
		}
		return nil
	})
	if opts.outside != nil {
		if mutateErr = opts.outside(mutateErr); mutateErr != nil {
			op.updates, op.authored = nil, op.loss
		}
	}
	if startErr != nil && !errors.Is(startErr, ErrDocOutsideSchema) {
		return writtenOperation{}, startErr
	}
	start := s.liveStartOf(write, before, startSchema, startErr)
	var readTree *pmdoc.Node
	if start.err == nil && len(write.updates) == 0 {
		readTree = start.before.Node()
	}
	rendered := func() error { return start.render(s) }
	if mutateErr != nil {
		return writtenOperation{}, joinedSchemaError(s.qualifyPlacementRetries(ctx, op.tx, write.artifactID, start.before.Node(), opts.refuse, actor, func() (string, error) {
			err := rendered()
			return start.markdown, err
		}, func() (*crdt.Doc, error) { return s.writeStateDocument(write) }, mutateErr), rendered)
	}
	if len(op.updates) == 0 {
		return writtenOperation{unchanged: true}, nil
	}
	touch := func(after *pmdoc.Node) error {
		touched := touchedTopLevel(before.Node(), after, idless, fragmentChanged)
		write.nameAsTheRoomDoes(&touched)
		op.touched = touched
		return s.refuseStoredStateConflict(write, touched)
	}
	if err := touch(tree.Node()); err != nil {
		return writtenOperation{}, err
	}
	if s.afterLiveChange != nil {
		s.afterLiveChange()
	}
	schema := pmdoc.ServedSchema()
	markdown, offsets, layout, err := writtenRendering(opts.rendered, tree)
	if err != nil {
		return writtenOperation{}, joinedSchemaError(err, rendered)
	}
	contentChanged, weighedFrom := true, (*pmdoc.Node)(nil)
	err = rendered()
	if err != nil && !errors.Is(err, ErrDocOutsideSchema) {
		return writtenOperation{}, err
	}
	unchanged := start.markdown == markdown
	if unchanged {
		markdown = start.markdown
	}
	if err == nil {
		contentChanged, weighedFrom = !unchanged, start.before.Node()
	}
	var added map[string]struct{}
	if contentChanged {
		added = addedAskBlockIDs(start.before.Node(), tree.Node())
	}
	if was := anchoredMarkSplits(start.before.Node()); len(was) > 0 {
		removed, err := recordRemovedMarkBlocks(nil, start.before.Node(), was, anchoredMarkSplits(tree.Node()))
		if err != nil {
			return writtenOperation{}, err
		}
		ledgerFrom(ctx).stageRemovedMarks(write, removed)
	}
	judge := func(previous, written renderedTree) ([]pmdoc.StoredMisread, error) {
		return s.refuseWrittenTree(ctx, op.tx, write.artifactID, growth{before: previous.markdown, after: written.markdown, unchanged: previous.markdown == written.markdown, anchors: anchorWatch{before: previous.tree, after: written.tree}, serverState: func() bool {
			return previous.tree != nil && written.tree.EqualOutsideServerState(previous.tree)
		}}, written, opts.refuse)
	}
	previous := renderedTree{tree: weighedFrom, markdown: start.markdown}
	written := renderedTree{tree: tree.Node(), markdown: markdown, offsets: offsets, layout: layout, schema: schema, state: state}
	if opts.rendered != nil {
		written.droppedLinks, written.stagedLinks = opts.rendered.droppedLinks, opts.rendered.stagedLinks
	}
	excused, err := judge(previous, written)
	if err != nil {
		working := s.stillWorkingIn(ctx)
		if previous, written, err = op.dropImageLinks(ctx, s, err, previous, written, opts.rendered, working); err != nil {
			return writtenOperation{}, err
		}
		if err := touch(written.tree); err != nil {
			return writtenOperation{}, err
		}
		if err := working(); err != nil {
			return writtenOperation{}, err
		}
		if excused, err = judge(previous, written); err != nil {
			return writtenOperation{}, err
		}
		contentChanged = weighedFrom == nil || start.markdown != written.markdown
	}
	if opts.stamp != nil {
		*opts.stamp = renderedStampOf(s.logger, write.artifactID, written)
	}
	made := writtenOperation{rendered: written, contentChanged: contentChanged, added: added, excused: excused, readTree: readTree}
	if op.read.warm() {
		made.rendering = publishedRendering{forkReadMark: op.read, rendered: layoutRenderingWith(written.schema, written.markdown, written.offsets, written.layout), forkVector: op.spec.forkVector}
	}
	return made, nil
}

type writtenOperation struct {
	rendered       renderedTree
	contentChanged bool
	unchanged      bool
	added          map[string]struct{}
	excused        []pmdoc.StoredMisread
	rendering      publishedRendering
	readTree       *pmdoc.Node
	touched        operationTouch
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
			working := stillWorking(notInTransaction)
			if write != nil {
				precondition, working = write.precondition, write.working
			}
			if HasTableAnchorMutation(retry.ops) {
				_, checkErr := runBatch(&batchTree{doc: retry.batch.beforeTree}, retry.ops, func(current *batchTree, operation model.EditOp) error {
					if precondition == nil {
						return s.validateTableEditAnchors(ctx, artifactID, current, operation)
					}
					_, _, checkErr := s.prevalidateTableEditAnchor(ctx, artifactID, current, operation)
					return checkErr
				}, retry.batch.before, nil, working)
				if checkErr != nil {
					return checkErr
				}
			}
			if precondition != nil {
				if _, checkErr := checkEditPrecondition(before, *precondition); checkErr != nil {
					return checkErr
				}
				if _, checkErr := requirePreconditionCoverage(&batchTree{doc: retry.batch.beforeTree}, retry.ops, *precondition, retry.batch.before, working); checkErr != nil {
					return checkErr
				}
			}
			if dropped := droppedAskBlocksSparse(retry.batch.beforeTree, retry.batch.tree); len(dropped) > 0 {
				if checkErr := s.refuseBatchDroppedAskBlocks(ctx, artifactID, dropped, retry.batch.tree, dropperOf(ctx, actor), false); checkErr != nil {
					return checkErr
				}
			}
			if checkErr := working(); checkErr != nil {
				return checkErr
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
			if checkErr := working(); checkErr != nil {
				return checkErr
			}
			markdown, offsets, renderErr := documentMarkdownValidWithOffsets(retry.valid)
			if renderErr != nil {
				return joinedSchemaError(renderErr, func() error { return outside })
			}
			judge := batchWrite{ops: retry.ops, batch: retry.batch, valid: retry.valid.Sparse()}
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
			held, err := retry.batch.beforeTree.Whole()
			if err != nil {
				return err
			}
			return refuseUnwritableRetry(live, retry.valid, held)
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

func refuseUnwritableRetry(state *crdt.Doc, valid pmdoc.ValidDocument, held *pmdoc.Node) error {
	if state == nil {
		return errors.New("a placement retry has no live document to write over")
	}
	fragment := state.GetXmlFragment(fragmentName)
	return state.TransactE(func(transaction *crdt.Transaction) error {
		return pmdoc.UpdateDocument(transaction, fragment, valid, held)
	})
}

type ErrUnkeptBlockIDs struct{}

func (e *ErrUnkeptBlockIDs) Error() string {
	return "the document holds a block with no id, or an id two blocks share, so no anchor can be named until the document keeps those ids; a read of the document after that shows the ids to anchor on"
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

func writtenRendering(written *renderedTree, tree pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	if written != nil && written.tree != nil && written.tree.EqualWithBlockIDs(tree.Node()) {
		return written.markdown, written.offsets, written.layout, nil
	}
	return documentRenderingValidWithLayout(tree)
}

func (s *Service) applyMargin(ctx context.Context, artifactID string, actor model.Actor, markID string, record MarkRecord) error {
	plain, err := toPlain(record)
	if err != nil {
		return err
	}
	op, err := s.openLiveOperation(ctx, artifactID)
	if err != nil {
		return err
	}
	defer op.abandon()
	again := false
	rendered, err := underDocumentSchema(ctx, artifactID, func() (renderedTree, error) {
		if again {
			if err := s.reforkLiveOperation(ctx, &op); err != nil {
				return renderedTree{}, err
			}
		}
		again = true
		return s.runMargin(ctx, &op, markID, plain)
	})
	if err != nil {
		return err
	}
	return s.recordLiveOperation(ctx, &op, actor, rendered, false, publishedRendering{})
}

func (s *Service) runMargin(ctx context.Context, op *liveOperation, markID string, plain any) (renderedTree, error) {
	op.margin = true
	rendered, reused := s.reuseRendering(op.write, "margin")
	var outsideSchema error
	var margin *marginWatch
	err := op.change(ctx, s, func(txn *crdt.Transaction) error {
		if !reused {
			rendered.schema = pmdoc.ServedSchema()
			valid, readErr := s.readOperationTree(op.write, txn)
			if readErr == nil {
				rendered.tree = valid.Node()
				rendered.markdown, rendered.offsets, rendered.layout, readErr = documentRenderingValidWithLayout(valid)
			}
			if readErr != nil {
				if !errors.Is(readErr, ErrDocOutsideSchema) {
					return readErr
				}
				outsideSchema = readErr
			}
		}
		marks := txn.GetMap(marksMapName)
		was, _ := txn.MapGet(marks, markID)
		marks.Set(txn, markID, plain)
		now, _ := txn.MapGet(marks, markID)
		margin = &marginWatch{was: map[string]int{markID: marginText(was)}, now: map[string]int{markID: marginText(now)}}
		rendered.state = versionStateIn(txn)
		if margin.now[markID] > margin.was[markID] {
			for _, held := range txn.MapEntries(marks) {
				margin.held += marginText(held)
			}
		}
		return nil
	})
	if err != nil {
		return renderedTree{}, err
	}
	if outsideSchema != nil {
		return renderedTree{}, outsideSchema
	}
	if err := refuseGrowth(growth{margin: margin, unchanged: true}); err != nil {
		return renderedTree{}, err
	}
	return rendered, nil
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
		return refs.BlockTargets(ctx, tx, artifactID, address, offsets, pointers, caller)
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
	seeded, _, err := seedRendering(markdown, notInTransaction)
	return seeded.markdown, err
}

func seedRendering(markdown string, working stillWorking) (seeded renderedTree, read pmdoc.WrittenReadBack, err error) {
	tree, _, read, err := parseWrittenReplacing(nil, markdown)
	if err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, err
	}
	if err := validateWrittenAskBlocks(tree); err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, &ErrInvalidAskBlock{Reason: err}
	}
	seeded, err = wholeDocumentRendering(tree, working)
	if err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, err
	}
	seeded.stagedLinks = read.DroppedImageLinks
	if seeded.droppedLinks > 0 {
		read = pmdoc.WrittenReadBack{}
	}
	checks := checkBlockNodes(seeded.tree)
	if err := refuseCICheckText(introducedCIChecks(checks, nil)); err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, err
	}
	if err := refuseCheckBranches(checks, nil); err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, err
	}
	return seeded, read, nil
}

func wholeDocumentRendering(tree *pmdoc.Node, working stillWorking) (whole renderedTree, err error) {
	if err := working(); err != nil {
		return renderedTree{}, err
	}
	whole.tree, whole.schema = tree, pmdoc.ServedSchema()
	if whole.markdown, whole.offsets, whole.layout, err = renderTreeWithLayout(tree); err != nil {
		return renderedTree{}, err
	}
	if err = weighRendering("", whole.markdown); err != nil {
		_, whole, err = fitWithoutImageLinks(err, renderedTree{}, whole, working)
	}
	return whole, err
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
	judged, held := ctx.Value(seedSchemaKey{}).(pmdoc.Schema)
	if held {
		ledgerFrom(ctx).tookSchema(artifactID, judged)
	}
	working := s.stillWorkingIn(ctx)
	made, err := repeatUnderDocumentSchema(ctx, artifactID, func(overtaken bool) (seedWrite, error) {
		if held && overtaken {
			return seedWrite{}, ErrSeedOvertaken
		}
		schema := pmdoc.ServedSchema()
		seeded, read, err := seedRendering(markdown, working)
		if err != nil {
			return seedWrite{}, err
		}
		if err := refuseBlockPointers(ctx, tx, artifactID, seeded.tree, nil, seeded.offsets); err != nil {
			return seedWrite{}, err
		}
		if err := refuseCICheckBlocks(ctx, tx, artifactID, introducedCIChecks(checkBlockNodes(seeded.tree), nil)); err != nil {
			return seedWrite{}, err
		}
		if err := refuseReadingsWithoutAnswers(ctx, tx, artifactID, seeded.tree, nil); err != nil {
			return seedWrite{}, err
		}
		update, state, err := encodeDocumentTreeState(seeded.tree)
		seeded.state = state
		if err != nil {
			return seedWrite{}, fmt.Errorf("seed live document tree: %w", err)
		}
		return seedWrite{
			rendered: seeded, read: read, update: update, askBlocks: askBlockIDs(seeded.tree),
			owes:  !isVersionedSeed(ctx) || seedOwesSettlement(seeded.tree),
			whole: wholeText{markdown: seeded.markdown, schemaVersion: pmdoc.DocumentSince(seeded.tree), stamp: renderStampOf(s.logger, artifactID, seeded.tree, schema)},
		}, nil
	})
	if err != nil {
		return Stored{}, err
	}
	appendCtx := ctx
	if !made.owes {
		appendCtx = withUnowedAppend(ctx)
	}
	if _, err := s.persistence.AppendUpdateTx(appendCtx, tx, artifactID, made.update, true); err != nil {
		return Stored{}, fmt.Errorf("seed live document: %w", err)
	}
	seeded := made.rendered
	s.logDroppedImageLinks(artifactID, seeded)
	ledgerFrom(ctx).seeded(artifactID, seeded, made.askBlocks, actor, made.owes)
	ledgerFrom(ctx).wroteReadBack(artifactID, made.read)
	if err := ledgerFrom(ctx).wroteWholeText(ctx, tx, artifactID, made.whole, seeded.tree); err != nil {
		return Stored{}, err
	}
	return Stored{Markdown: seeded.markdown, Tree: seeded.tree}, nil
}

type seedSchemaKey struct{}

// WithSeedSchema holds the seed of a document written on ctx to schema, the one its caller judged
// the text under: where an install overtakes it, the seed answers ErrSeedOvertaken in place of
// another run, so the caller judges the text again before it writes.
func WithSeedSchema(ctx context.Context, schema pmdoc.Schema) context.Context {
	return context.WithValue(ctx, seedSchemaKey{}, schema)
}

type seedWrite struct {
	rendered  renderedTree
	read      pmdoc.WrittenReadBack
	update    []byte
	askBlocks map[string]struct{}
	owes      bool
	whole     wholeText
}

type textRefusalError struct{ error }

func (e *textRefusalError) Unwrap() error { return e.error }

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
	if precondition != nil {
		write, err := s.joinLiveWrite(ctx, ledgerFrom(ctx), artifactID)
		if err != nil {
			return Stored{}, err
		}
		write.conditional = true
	}
	var canonical string
	var read pmdoc.WrittenReadBack
	var unchanged bool
	var written renderedTree
	var orphans int
	var whole wholeText
	var dropChecks func() error
	var roomRemovals map[string]map[string]heldRemoval
	options := liveWriteOptions{rendered: &written, stamp: &whole.stamp, capRebuild: capRebuildUpload}
	options.outside = func(mutationErr error) error {
		if dropChecks == nil {
			return mutationErr
		}
		if err := dropChecks(); err != nil {
			return err
		}
		return mutationErr
	}
	err = s.applyLiveOperation(ctx, artifactID, actor, options, func(txn *crdt.Transaction, start pmdoc.ValidDocument) (pmdoc.ValidDocument, error) {
		unchanged, dropChecks, roomRemovals, orphans = false, nil, nil, 0
		fragment := txn.GetXmlFragment(fragmentName)
		valid, err := startTree(start, txn)
		current := valid.Node()
		var currentMarkdown string
		if err == nil {
			currentMarkdown, err = documentMarkdownValid(valid)
		}
		repairing := errors.Is(err, ErrDocOutsideSchema)
		if err != nil && !repairing {
			return pmdoc.ValidDocument{}, err
		}
		if repairing {
			current = nil
		}
		if repairing {
			if precondition.ChecksContent() {
				return pmdoc.ValidDocument{}, ErrPreconditionUnavailable
			}
		} else if precondition.ChecksContent() {
			if _, err := checkEditPrecondition(current, *precondition); err != nil {
				return pmdoc.ValidDocument{}, err
			}
		}
		working := s.stillWorkingIn(ctx)
		if err := working(); err != nil {
			return pmdoc.ValidDocument{}, err
		}
		upload, err := readUpload(pmdoc.ParseWritten, current, markdown)
		if err != nil {
			return pmdoc.ValidDocument{}, err
		}
		if err := working(); err != nil {
			return pmdoc.ValidDocument{}, err
		}
		if upload, err = upload.withoutImageLinksWhereTooLarge(markdown, currentMarkdown, working); err != nil {
			return pmdoc.ValidDocument{}, err
		}
		current, written, read = upload.live, upload.stored, upload.read
		target := written.tree
		canonical = written.markdown
		if repairing {
			if err := validateWrittenAskBlocks(target); err != nil {
				return pmdoc.ValidDocument{}, &ErrInvalidAskBlock{Reason: err}
			}
			dropChecks = func() error { return s.refuseDroppedAskBlocks(ctx, artifactID, target, by) }
		} else {
			if err := refuseChangedAsks(current, target, readWrittenAskBlockStrictly, newAskMarkdown()); err != nil {
				return pmdoc.ValidDocument{}, &ErrInvalidAskBlock{Reason: err}
			}
			dropped := droppedAskBlocks(current, target)
			dropChecks = func() error {
				if len(dropped) > 0 {
					if err := answerDroppedAnsweredAsks(ctx, s.queryFrom(ctx), artifactID, pmdoc.WholeDocument(target), droppedBlock(dropped), by, false); err != nil {
						return err
					}
				}
				authors, err := s.pendingRoomAuthors(ctx, tx, artifactID, joinedLiveWrite(ctx, artifactID))
				if err != nil {
					return err
				}
				roomRemovals, err = ledgerFrom(ctx).captureRemovals(func() error {
					return holdRoomRemovals(ctx, tx, artifactID, current, authors)
				})
				return err
			}
		}
		whole = wholeText{markdown: canonical, schemaVersion: pmdoc.DocumentSince(target), repaired: repairing}
		if !repairing && currentMarkdown == canonical {
			unchanged = true
			return valid, nil
		}
		type reanchor struct {
			mark  anchoredMark
			place pmdoc.Range
			attrs pmdoc.MarkAttrs
		}
		reanchors := make([]reanchor, 0, len(anchors))
		var decided map[anchorRowKey]markRecord
		if !repairing && len(anchors) > 0 {
			keys := make([]pmdoc.MarkRef, len(anchors))
			for index, row := range anchors {
				keys[index] = row.markRef()
			}
			stands, err := upload.stands.In(current, target)
			if err != nil {
				return pmdoc.ValidDocument{}, err
			}
			placing := uploadAnchors{
				live: current, target: target, stands: stands, aligned: upload.stands,
				liveQuotes: valid.QuoteFinder(), uploaded: pmdoc.NewQuoteFinder(target),
			}
			marks, err := placing.choose(anchors, pmdoc.FindMarkPlaces(current, keys))
			if err != nil {
				return pmdoc.ValidDocument{}, err
			}
			var places map[pmdoc.MarkRef]pmdoc.Range
			if places, decided, orphans, err = placing.decide(anchors, marks); err != nil {
				return pmdoc.ValidDocument{}, err
			}
			for index, mark := range anchors {
				place, placed := places[keys[index]]
				if !placed {
					continue
				}
				reanchors = append(reanchors, reanchor{mark: mark, place: place, attrs: marks[keys[index]].Attrs})
			}
			if err := working(); err != nil {
				return pmdoc.ValidDocument{}, err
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
				writer := pmdoc.NewMarkWriter(scratchFragment)
				for _, reanchor := range reanchors {
					mark := pmdoc.Mark{Type: reanchor.mark.markType, Attrs: reanchor.attrs}
					refused := writer.Mark(txn, reanchor.place, mark)
					if refused == nil || errors.Is(refused, pmdoc.ErrTargetNotFound) {
						continue
					}
					return reanchorError(reanchor.mark, refused)
				}
				var err error
				write, err = pmdoc.ReadInTransaction(txn, scratchFragment)
				return err
			}); err != nil {
				return pmdoc.ValidDocument{}, err
			}
		}
		if held := joinedLiveWrite(ctx, artifactID); held != nil {
			ledgerFrom(ctx).stageUploadVerdicts(held, anchors, decided)
		}
		if err := working(); err != nil {
			return pmdoc.ValidDocument{}, err
		}
		if length := fragment.Len(); repairing && length > 0 {
			fragment.Delete(txn, 0, length)
		}
		if err := writeJudged(txn, fragment, write); err != nil {
			return pmdoc.ValidDocument{}, err
		}
		written.state = versionStateIn(txn).withTransformed(write, target)
		return pmdoc.ValidDocument{}, nil
	})
	if err != nil && !(unchanged && errors.Is(err, websocket.ErrNoChanges)) {
		var refused *textRefusalError
		if errors.As(err, &refused) {
			return Stored{}, refused.error
		}
		return Stored{}, wrapUnlessTooLarge(err, "replace live document")
	}
	ledger := ledgerFrom(ctx)
	ledger.uploaded(artifactID, orphans)
	ledger.stageRemovals(roomRemovals)
	ledger.wroteReadBack(artifactID, read)
	if err := ledger.wroteWholeText(ctx, tx, artifactID, whole, written.tree); err != nil {
		return Stored{}, err
	}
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
	if count < 2 {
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
	return answerDroppedAnsweredAsks(ctx, q, artifactID, pmdoc.WholeDocument(target), func(blockID string) bool {
		_, kept := held[blockID]
		return !kept
	}, by, true)
}

func (s *Service) refuseBatchDroppedAskBlocks(ctx context.Context, artifactID string, dropped map[string]struct{}, after *pmdoc.SparseDocument, by dropper, record bool) error {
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
		select block_id from `+askrows.Judged(askrows.BlockID, askrows.BlockArtifactID, askrows.RowOpen)+` a
		where block_artifact_id = $1 and row_open and block_id is not null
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

func refuseDroppedAnsweredAsks(ctx context.Context, q store.Queryer, artifactID string, after *pmdoc.SparseDocument, lost func(blockID string) bool, standing bool) error {
	rows, err := q.Query(ctx, `
		select k.id::text, k.block_id, k.question, k.issue_key,
		       d.issue_key, coalesce(d.project_key, ''), d.session_id, d.slug, d.kind, d.is_primary
		from `+askrows.Judged(askrows.ID, askrows.IssueKey, askrows.BlockID, askrows.BlockArtifactID, askrows.Question, askrows.RowState)+` k
		join artifacts d on d.id = k.block_artifact_id
		where k.block_artifact_id = $1 and k.row_state = 'answered' and k.block_id is not null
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
	after.WalkRead(func(node *pmdoc.Node) bool {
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
	return droppedAskBlocksSparse(pmdoc.WholeDocument(before), pmdoc.WholeDocument(after))
}

func (s *Service) Text(ctx context.Context, artifactID string) (string, error) {
	text, err := s.renderedRead(ctx, artifactID, readRendered, func(tree *pmdoc.Node) (renderedDocument, error) {
		markdown, err := documentMarkdown(tree)
		return renderedDocument{markdown: markdown}, err
	})
	if text == nil {
		return "", err
	}
	return text.markdown, nil
}

func (s *Service) renderedRead(ctx context.Context, artifactID string, mode documentReadMode, render func(*pmdoc.Node) (renderedDocument, error)) (*renderedDocument, error) {
	return underOneSchema(ctx, func(ctx context.Context, _ pmdoc.Schema) (*renderedDocument, error) {
		read, tree, err := s.readDocumentMode(ctx, artifactID, mode)
		if err != nil {
			return nil, err
		}
		if s.afterDocumentRead != nil {
			s.afterDocumentRead(artifactID)
		}
		switch {
		case read != nil:
			return &renderedDocument{markdown: read.markdown, token: read.token, blocks: read.blocks, tree: tree}, nil
		case tree == nil:
			return nil, nil
		}
		text, err := render(tree)
		if err != nil {
			return nil, err
		}
		text.tree = tree
		return &text, nil
	})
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
	type latestRead struct {
		stored versions.Stored
		token  string
	}
	read, err := underOneSchema(ctx, func(ctx context.Context, _ pmdoc.Schema) (latestRead, error) {
		stored, token, err := s.latestTextUnder(ctx, artifactID, withToken)
		return latestRead{stored: stored, token: token}, err
	})
	return read.stored, read.token, err
}

func (s *Service) latestTextUnder(ctx context.Context, artifactID string, withToken bool) (versions.Stored, string, error) {
	stored, token, served, err := s.storedText(ctx, artifactID)
	if err != nil || served {
		return stored, token, err
	}
	text, err := s.renderedRead(ctx, artifactID, readCommitted, func(tree *pmdoc.Node) (rendered renderedDocument, err error) {
		if withToken {
			rendered.markdown, rendered.token, err = renderTokenTree(tree)
		} else {
			rendered.markdown, err = documentMarkdown(tree)
		}
		return rendered, err
	})
	if text == nil {
		return versions.Stored{}, "", err
	}
	return versions.Stored{Text: text.markdown}, text.token, nil
}

type documentReadMode uint8

const (
	readTreeOnly documentReadMode = iota
	readRendered
	readRenderedWithAsks
	readCommitted
)

func (mode documentReadMode) holdsCommittedWrites() bool {
	return mode == readCommitted || mode == readRenderedWithAsks
}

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
		tree, err := s.readForkTree(ctx, joinedLiveWrite(ctx, artifactID))
		return nil, tree.Node(), true, err
	}
	if s.srv.GetDoc(artifactID) == nil {
		return nil, nil, false, nil
	}
	stored, deletes, err := s.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		return nil, nil, false, err
	}
	live := s.residentRoomAt(artifactID, deletes)
	if live == nil {
		return nil, nil, false, nil
	}
	if !s.roomHoldsHead(live, stored) || mode.holdsCommittedWrites() && s.cursorOf(live).lacksPublish() {
		tree, err := s.treeBehindHead(ctx, artifactID, live)
		return nil, tree, true, err
	}
	if mode != readTreeOnly {
		if rendering := s.renderingOf(live); rendering != nil {
			read, tree, err := rendering.residentRead(ctx, live, mode == readRenderedWithAsks)
			return read, tree, true, err
		}
	}
	tree, err := s.liveTree(live)
	return nil, tree, true, err
}

func (s *Service) loadTree(ctx context.Context, artifactID string) (*pmdoc.Node, *guardedLoadResult, error) {
	tree, loaded, _, err := s.loadDecodedTree(ctx, artifactID)
	return tree, loaded, err
}

func (s *Service) loadDecodedTree(ctx context.Context, artifactID string) (*pmdoc.Node, *guardedLoadResult, *crdt.Doc, error) {
	tree, held, err := s.heldTree(ctx, artifactID)
	if err != nil || held {
		return tree, nil, nil, err
	}
	var loaded guardedLoadResult
	err = whileLoading(ctx, func() (err error) {
		loaded, err = loadRoomHistory(ctx, s.persistence, artifactID)
		return err
	})
	if err != nil {
		if store.ClientLeft(ctx, err) {
			return nil, nil, nil, clientEndedLoad(ctx, err)
		}
		if !blamesDocument(err) {
			return nil, nil, nil, err
		}
		s.failRoom(artifactID, err)
		return nil, nil, nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	if len(loaded.Update) == 0 && len(loaded.guarded) == 0 {
		return nil, &loaded, nil, nil
	}
	doc := newCappedDocumentCopy(s.maxPendingItems)
	if err := decodeStoredState(doc, loaded.Update); err != nil {
		s.failRoom(artifactID, fmt.Errorf("decode live document: %w", err))
		return nil, nil, nil, fmt.Errorf("%w: decode live document: %w", ErrDocumentUnloadable, err)
	}
	if err := restoreGuardedScratch(doc, loaded.guarded); err != nil {
		return nil, nil, nil, fmt.Errorf("judge the stored document's guarded part: %w", err)
	}
	tree, err = treeOf(doc)
	return tree, &loaded, doc, err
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
	text, err := s.renderedRead(ctx, artifactID, readRendered, renderDocumentTree)
	if text == nil {
		return "", nil, err
	}
	return text.markdown, slices.Clone(text.blocks), nil
}

func (s *Service) indexedRead(ctx context.Context, artifactID string) (markdown string, blocks []pmdoc.BlockOffset, tree *pmdoc.Node, hasState bool, err error) {
	text, err := s.renderedRead(ctx, artifactID, readRendered, renderDocumentTree)
	if text == nil {
		return "", nil, nil, false, err
	}
	return text.markdown, artifactBlockOffsets(text.blocks), text.tree, true, nil
}

func artifactBlockOffsets(blocks []model.ArtifactBlock) []pmdoc.BlockOffset {
	if blocks == nil {
		return nil
	}
	offsets := make([]pmdoc.BlockOffset, len(blocks))
	for index, block := range blocks {
		offsets[index] = pmdoc.BlockOffset{ID: block.ID, Type: block.Type, From: block.From, To: block.To, Attributes: block.Attributes}
	}
	return offsets
}

func (s *Service) TextWithTokenAndBlocks(ctx context.Context, artifactID string) (string, string, []model.ArtifactBlock, error) {
	text, err := s.renderedRead(ctx, artifactID, readRendered, func(tree *pmdoc.Node) (renderedDocument, error) {
		rendered, err := renderDocumentTree(tree)
		if err == nil {
			err = rendered.tokenErr
		}
		return rendered, err
	})
	if text == nil {
		return "", "", nil, err
	}
	return text.markdown, text.token, slices.Clone(text.blocks), nil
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

func repeatableBlockIDs(namespace uuid.UUID, sum [sha256.Size]byte) func() string {
	const prefix = 2*sha256.Size + 1
	name := make([]byte, prefix, prefix+20)
	hex.Encode(name, sum[:])
	name[prefix-1] = '\n'
	n := 0
	return func() string {
		name = strconv.AppendInt(name[:prefix], int64(n), 10)
		n++
		return uuid.NewSHA1(namespace, name).String()
	}
}

func VersionRenderingBlocks(stored versions.Stored) (string, []model.ArtifactBlock, error) {
	if err := stored.Admit(); err != nil {
		return "", nil, documentSchemaError(err)
	}
	tree, err := pmdoc.ParseRenderingWithBlockIDs(pmdoc.LineFeeds(stored.Text),
		repeatableBlockIDs(versionBlockIDNamespace, sha256.Sum256([]byte(stored.Text))))
	if err != nil {
		return "", nil, documentSchemaError(err)
	}
	return documentBlocks(tree)
}

func VersionBlocks(artifactID string, stored versions.Stored) (string, []model.ArtifactBlock, error) {
	if err := stored.Admit(); err != nil {
		return "", nil, documentSchemaError(err)
	}
	tree, err := pmdoc.ParseVersionRendering(pmdoc.LineFeeds(stored.Text), artifactID)
	if err != nil {
		return "", nil, documentSchemaError(err)
	}
	markdown, blocks, err := documentBlocks(tree)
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
	tree     *pmdoc.Node
	markdown string
	offsets  []pmdoc.BlockOffset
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
	return renderedDocument{markdown: markdown, offsets: offsets, blocks: blocks, token: tokens.document, tokenErr: tokens.documentErr}, nil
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
	rendered, capture, err := s.captureLiveTextAndAuthors(ctx, artifactID, nil)
	if err != nil {
		return VersionResult{}, err
	}
	latest, err := latestVersion(ctx, tx, artifactID)
	if err != nil {
		return VersionResult{}, err
	}
	otherRenderer := pmdoc.OtherRenderer(latest.rendererVersion)
	reads := func(cause string) bool {
		return storedVersionReadsAs(ctx, artifactID, latest.stored(), rendered.markdown, cause, pmdoc.ServedSchema())
	}
	if latest.markdown == rendered.markdown ||
		otherRenderer && pmdoc.MayHold(latest.rendererVersion, latest.markdown, rendered.markdown) && reads(wholeCauseOtherRenderer) {
		return VersionResult{Version: latest.Version, held: rendered}, nil // kept for one release: decisions-step
	}
	if !otherRenderer {
		changed, err := contentChangedSinceVersion(ctx, tx, artifactID, latest.docUpdateVersion)
		if err != nil {
			return VersionResult{}, err
		}
		if !changed && reads(wholeCauseRespelledVersion) {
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
	closedIssue := settles && !open
	result, err := s.writeVersionTx(ctx, tx, artifactID, rendered, actor, &versionWrite{
		authors:          actorSlice(capture.authors),
		capture:          &capture,
		docUpdateVersion: rendered.head,
		steps:            steps, // kept for one release: decisions-step
		closedIssue:      closedIssue,
		settlement:       settles,
		removals: func(tree *pmdoc.Node) error {
			return holdRoomReadRemovals(ctx, tx, artifactID, tree, capture.roomAuthors())
		},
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
	if pmdoc.AdmitDeclared(declared, stored) != nil {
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
	return stored == rendering || pmdoc.OtherRenderer(stamp) && pmdoc.MayHold(stamp, stored, rendering) && readsAs(stored, declared, rendering)
}

func holdsRenderingUnder(schema pmdoc.Schema, stored string, stamp *int, declared int, digest, rendering string) bool {
	return holdsRendering(stored, stamp, declared, rendering) ||
		!pmdoc.OtherRenderer(stamp) && !schema.MatchesStoredDigest(digest) && readsAs(stored, declared, rendering)
}

var versionTextRead = `
		select case when $3::integer is null then ''
		            when ` + versions.DocumentSizeOf("v") + ` = $3 or v.renderer_version is distinct from $4
		                 or ` + versions.SchemaDigestOf("v") + ` not in ($5, $6)
		            then ` + versions.TextOf("v") + ` end,
		       v.renderer_version, coalesce(` + versions.SchemaVersionOf("v") + `, 0), ` + versions.SchemaDigestOf("v") + `
		from artifact_versions v
		where v.artifact_id = $1 and v.number = $2 and ` + versions.IsDocument("v")

func readVersionText(ctx context.Context, tx pgx.Tx, artifactID string, number int, rendering *string) (stored *string, stamp *int, declared int, digest string, err error) {
	var size any
	if rendering != nil {
		size = len(*rendering)
	}
	schema := pmdoc.ServedSchema()
	err = tx.QueryRow(ctx, versionTextRead, artifactID, number, size, pmdoc.RendererVersion, schema.Digest(), schema.StorageIdentity()).
		Scan(&stored, &stamp, &declared, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, 0, "", nil
	}
	if err != nil {
		return nil, nil, 0, "", fmt.Errorf("read document version %d: %w", number, err)
	}
	return stored, stamp, declared, digest, nil
}

func (s *Service) prevalidateLiveOperations(ctx context.Context, tx pgx.Tx, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition, actor model.Actor, working stillWorking) ([]tableAnchorSnapshot, error) {
	tree, err := s.prevalidationTree(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	snapshots, err := s.prevalidateOperations(ctx, artifactID, tree, ops, working)
	if err != nil {
		return nil, s.qualifyPlacementRetries(ctx, tx, artifactID, tree, &batchWrite{ops: ops, precondition: precondition, working: working}, actor, func() (string, error) {
			return documentMarkdown(tree)
		}, func() (*crdt.Doc, error) { return s.prevalidationDocument(ctx, joinedLiveWrite(ctx, artifactID)) }, err)
	}
	return snapshots, nil
}

func (s *Service) prevalidationTree(ctx context.Context, artifactID string) (*pmdoc.Node, error) {
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil || write.opened || len(write.updates) > 0 {
		return s.docTree(ctx, artifactID)
	}
	live, err := s.residentRoom(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	if live != nil {
		return s.liveTree(live)
	}
	document, err := s.preloaded(ctx, write)
	if err != nil {
		return nil, editLoadError(clientEndedLoad(ctx, err))
	}
	if document != nil {
		return treeOf(document.Doc)
	}
	return s.storedTree(ctx, artifactID)
}

var (
	tableAskAnchorsQuery = `
		select id::text, anchor->>'mark_id', row_open
		from ` + asksAnchorTarget.from + `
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
		var id, markID string
		var open bool
		if err := rows.Scan(&id, &markID, &open); err != nil {
			rows.Close()
			return fmt.Errorf("scan table ask anchor: %w", err)
		}
		seen[markID] = struct{}{}
		if open {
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
	err := s.whileRoomLoads(ctx, artifactID, func() error {
		return s.srv.Apply(ctx, artifactID, func(_ *crdt.Doc, _ func(func(*crdt.Transaction))) {})
	})
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return err
	}
	return nil
}

func (s *Service) currentToken(ctx context.Context, artifactID string) (string, error) {
	tree, err := s.docTree(ctx, artifactID)
	if err != nil {
		return "", err
	}
	return nodeToken(tree)
}

func (s *Service) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (EditOutcome, error) {
	ctx = withCallerContent(ctx, s.safeDeleteHooks, precondition)
	tx, joined := txFromContext(ctx)
	if !joined {
		return EditOutcome{}, errUnjoined
	}
	if live := joinedLiveWrite(ctx, artifactID); live != nil {
		live.startAgentEdit()
	}
	outcome, err := s.applyOps(ctx, tx, artifactID, ops, actor, precondition)
	if err == nil && outcome.Changed {
		noteAgentEdit(ctx, artifactID)
	}
	return outcome, err
}

func (s *Service) applyOps(ctx context.Context, tx pgx.Tx, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (EditOutcome, error) {
	working := s.stillWorkingIn(ctx)
	if !precondition.ChecksContent() {
		return s.applyOpsUnconditional(ctx, artifactID, ops, actor, working)
	}
	live, err := s.joinLiveWrite(ctx, ledgerFrom(ctx), artifactID)
	if err != nil {
		return EditOutcome{}, err
	}
	live.conditionalEdit = true
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		return EditOutcome{}, err
	}
	if len(ops) == 0 {
		tree, err := s.docTree(ctx, artifactID)
		if err != nil {
			return EditOutcome{}, err
		}
		token, err := checkEditPrecondition(tree, *precondition)
		if err != nil {
			return EditOutcome{}, err
		}
		return EditOutcome{Token: token}, nil
	}
	var snapshots []tableAnchorSnapshot
	if HasTableAnchorMutation(ops) {
		snapshots, err = s.prevalidateLiveOperations(ctx, tx, artifactID, ops, precondition, actor, s.stillWorkingIn(ctx))
		if err != nil {
			return EditOutcome{}, fmt.Errorf("prevalidate live document operations: %w", err)
		}
		if err := checkTableAnchorRows(ctx, tx, artifactID, snapshots); err != nil {
			return EditOutcome{}, err
		}
	}
	write := batchWrite{ops: ops, precondition: precondition, snapshots: snapshots, working: working}
	options := write.options()
	options.batch = func(txn *crdt.Transaction) (writtenOperation, error) {
		return s.runEditBatch(ctx, artifactID, txn, &write)
	}
	options.outside = func(err error) error {
		return s.finishBatch(ctx, artifactID, &write, dropperOf(ctx, actor), err)
	}
	err = s.applyLiveOperation(ctx, artifactID, actor, options, nil)
	if err != nil {
		if errors.Is(err, websocket.ErrNoChanges) {
			return write.outcome, nil
		}
		err = invalidBlockPointerOp(err)
		if isEditRefusal(err) {
			return EditOutcome{}, err
		}
		return EditOutcome{}, fmt.Errorf("apply live document operations: %w", err)
	}
	return write.outcome, nil
}

type batchWrite struct {
	ops             []model.EditOp
	batch           editBatch
	valid           pmdoc.ValidSparseDocument
	snapshots       []tableAnchorSnapshot
	written         renderedTree
	outcome         EditOutcome
	precondition    *model.EditPrecondition
	working         stillWorking
	before          string
	from            *pmdoc.Layout
	anchors         anchorWatch
	stored          pmdoc.StoredVerdict
	cause           string
	excused         []pmdoc.StoredMisread
	stamped         []stampedAsk
	tableChecks     []batchTableAnchor
	outsideSchema   bool
	whole           bool
	retryBefore     *pmdoc.Node
	unread          error
	attributes      *pmdoc.Node
	priorAttributes *pmdoc.Node
}

type batchTableAnchor struct {
	tableAnchorSnapshot
	marks     []pmdoc.MarkRef
	operation int
}

func (w *batchWrite) options() liveWriteOptions {
	return liveWriteOptions{rendered: &w.written, refuse: w, capRebuild: capRebuildEdit}
}

func (w *batchWrite) judgeStored(beforeValid bool, previous string, after *pmdoc.Node, markdown string) ([]pmdoc.StoredMisread, error) {
	var before *pmdoc.Node
	if beforeValid {
		var err error
		before, err = w.batch.beforeTree.Whole()
		if err != nil {
			return nil, err
		}
	}
	verdict, err := pmdoc.RefuseMisreadStored(before, previous, after, markdown, w.batch.kept)
	if err != nil {
		return nil, err
	}
	if verdict.Refusal != nil {
		return nil, w.batch.storedRefusal(w.ops, w.valid, verdict)
	}
	return verdict.Excused, nil
}

func (s *Service) finishBatch(ctx context.Context, artifactID string, write *batchWrite, by dropper, mutationErr error) error {
	for _, check := range write.tableChecks {
		if err := s.rejectLiveTableAnchors(ctx, artifactID, check.axis, check.index, check.marks); err != nil {
			return stampOperation(check.operation, err)
		}
		if write.precondition != nil && write.snapshots == nil {
			if err := s.rejectUnindexedTableMarks(ctx, artifactID, check.axis, check.index, check.marks); err != nil {
				return stampOperation(check.operation, err)
			}
		}
	}
	if mutationErr != nil {
		return mutationErr
	}
	batch := write.batch
	if held := joinedLiveWrite(ctx, artifactID); held != nil {
		ledgerFrom(ctx).stageRemovedMarks(held, batch.removedMarks)
	}
	if dropped := droppedAskBlocksSparse(batch.beforeTree, batch.tree); len(dropped) > 0 {
		if err := s.refuseBatchDroppedAskBlocks(ctx, artifactID, dropped, batch.tree, by, true); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) judgeBatch(ctx context.Context, artifactID string, write *batchWrite) error {
	if err := write.working(); err != nil {
		return err
	}
	batch := write.batch
	if batch.before == batch.after && !write.outsideSchema {
		s.registerStampedAskBlocks(ctx, artifactID, write.stamped)
		return nil
	}
	if err := refuseGrowth(growth{
		before: write.before, after: write.written.markdown,
		beforeLayout: write.from, afterLayout: write.written.layout,
		unchanged: write.before == write.written.markdown, anchors: write.anchors,
		serverState: func() bool { return !write.outsideSchema && batch.tree.EqualOutsideServerState(batch.beforeTree) },
	}); err != nil {
		return err
	}
	if write.before != write.written.markdown {
		verdict := write.stored
		if write.cause != "" {
			var before *pmdoc.Node
			if !write.outsideSchema {
				var err error
				if before, err = batch.beforeTree.Whole(); err != nil {
					return err
				}
			}
			after, err := batch.tree.Whole()
			if err != nil {
				return err
			}
			done := batch.write.wholeRenderAt("RefuseMisreadStored", write.cause)
			batch.write.countWholeRender()
			verdict, err = pmdoc.RefuseMisreadStored(before, write.before, after, write.written.markdown, batch.kept)
			done()
			if err != nil {
				return err
			}
		}
		if verdict.Refusal != nil {
			return batch.storedRefusal(write.ops, write.valid, verdict)
		}
		write.excused = verdict.Excused
	}
	if err := s.refuseSparseWrittenTree(ctx, artifactID, write); err != nil {
		return err
	}
	s.registerStampedAskBlocks(ctx, artifactID, write.stamped)
	return nil
}

func (s *Service) applyOpsUnconditional(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, working stillWorking) (EditOutcome, error) {
	if len(ops) == 0 {
		token, err := s.currentToken(ctx, artifactID)
		if err != nil {
			return EditOutcome{}, err
		}
		return EditOutcome{Token: token}, nil
	}
	write := batchWrite{ops: ops, working: working}
	options := write.options()
	options.batch = func(txn *crdt.Transaction) (writtenOperation, error) {
		return s.runEditBatch(ctx, artifactID, txn, &write)
	}
	options.outside = func(err error) error {
		return s.finishBatch(ctx, artifactID, &write, dropperOf(ctx, actor), err)
	}
	err := s.applyLiveOperation(ctx, artifactID, actor, options, nil)
	if err != nil {
		if errors.Is(err, websocket.ErrNoChanges) {
			return write.outcome, nil
		}
		err = invalidBlockPointerOp(err)
		if isEditRefusal(err) {
			return EditOutcome{}, err
		}
		return EditOutcome{}, fmt.Errorf("apply live document operations: %w", err)
	}
	return write.outcome, nil
}

func (s *Service) refuseSparseWrittenTree(ctx context.Context, artifactID string, write *batchWrite) error {
	tx, joined := txFromContext(ctx)
	if !joined {
		return errUnjoined
	}
	prior := write.batch.beforeTree
	priorAttributes := write.priorAttributes
	if write.outsideSchema {
		prior, priorAttributes = nil, nil
	}
	checks := checkBlockNodesSparse(write.batch.tree)
	introduced := introducedCIChecksSparse(checks, prior)
	if err := refuseCICheckText(introduced); err != nil {
		return err
	}
	if err := refuseCheckBranchesSparse(checks, prior); err != nil {
		return err
	}
	if err := refuseBlockPointers(ctx, tx, artifactID, write.attributes, priorAttributes, write.written.offsets); err != nil {
		return err
	}
	if err := refuseCICheckBlocks(ctx, tx, artifactID, introduced); err != nil {
		return err
	}
	return refuseReadingsWithoutAnswersSparse(ctx, tx, artifactID, write.batch.tree, prior)
}

func (s *Service) runEditBatch(ctx context.Context, artifactID string, txn *crdt.Transaction, judgment *batchWrite) (writtenOperation, error) {
	ops, precondition, working, snapshots, whole := judgment.ops, judgment.precondition, judgment.working, judgment.snapshots, judgment.whole
	*judgment = batchWrite{ops: ops, precondition: precondition, working: working, snapshots: snapshots, whole: whole}
	write := joinedLiveWrite(ctx, artifactID)
	fragment := txn.GetXmlFragment(fragmentName)
	layout, markdown := heldBatchLayout(write)
	if !whole {
		s.renderPaths.countBatchStart(write, layout)
	}
	sparse, err := s.newSparseBatch(write, txn, fragment, pmdoc.ServedSchema(), layout, markdown, precondition != nil)
	if err != nil {
		return writtenOperation{}, err
	}
	if whole {
		if err := sparse.fillAll(); err != nil {
			return writtenOperation{}, err
		}
	}
	judgment.before = sparse.markdown
	marksBefore := sparse.doc.AnchorMarkBytes(sparse.census)
	before, err := sparse.token()
	if err != nil {
		return writtenOperation{}, err
	}
	if precondition != nil {
		if _, err := sparse.checkPrecondition(before, *precondition); err != nil {
			return writtenOperation{}, adviseRemovedPreconditionBlock(sparseBatchTree(sparse), ops, err)
		}
	}
	if expected := reviewedDocument(ctx); expected != "" && expected != before {
		return writtenOperation{}, reviewedDocumentChanged(expected, before)
	}
	if sparse.layout != nil {
		if err := measureOwedIndexTotals(sparse, write); err != nil {
			return writtenOperation{}, err
		}
	}
	stamped, repaired, outsideSchema, err := stampSparseAskBlockIDs(sparse)
	if err != nil {
		return writtenOperation{}, err
	}
	if repaired && (sparse.layout.BlocksMeasured() || sparse.layout.HoldsDocumentTotals()) {
		sparse.layout, err = sparse.layout.WithStampedStoredIDs(sparse.markdown, sparse.doc, sparse.census.RepairBlocks())
		if err != nil {
			return writtenOperation{}, err
		}
	}
	var started *layoutRendering
	if layout == nil {
		if err := sparse.fillAll(); err != nil {
			return writtenOperation{}, err
		}
		whole, err := sparse.doc.Whole()
		if err != nil {
			return writtenOperation{}, err
		}
		_, cause := write.spliceInto()
		if cause == wholeCauseNoRendering && write.wholeCause() == wholeCauseLoad {
			cause = wholeCauseLoad
		}
		done := write.wholeRenderAt("batch rendering", cause)
		write.countWholeRender()
		var offsets []pmdoc.BlockOffset
		sparse.markdown, offsets, sparse.layout, err = documentRenderingWithLayout(whole)
		done()
		if err != nil {
			return writtenOperation{}, err
		}
		started = layoutRenderingWith(sparse.layout.Schema(), sparse.markdown, offsets, sparse.layout)
		if err := measuredEditRendering(sparse.doc, sparse.markdown, sparse.layout); err != nil {
			return writtenOperation{}, err
		}
	}
	if err := measureOwedIndexTotals(sparse, write); err != nil {
		return writtenOperation{}, err
	}
	judgment.before = sparse.markdown
	start := sparseBatchTree(sparse)
	operation := 0
	checkTables := func(current *batchTree, op model.EditOp) error {
		snapshot, marks, table, err := tableAnchorCheck(current, op)
		if err == nil && table {
			if snapshots != nil {
				index := len(judgment.tableChecks)
				if index >= len(snapshots) || snapshots[index].signature != snapshot.signature {
					return &ErrInvalidOp{Field: "index", Reason: "table anchors changed during validation; retry"}
				}
			}
			judgment.tableChecks = append(judgment.tableChecks, batchTableAnchor{tableAnchorSnapshot: snapshot, marks: marks, operation: operation})
		}
		operation++
		return err
	}
	var batch editBatch
	var unguarded []model.EditBlockPrecondition
	if precondition != nil {
		batch, unguarded, err = applyGuardedBatch(start, ops, *precondition, checkTables, before, working)
	} else {
		batch, err = applyBatch(start, ops, checkTables, before, working)
	}
	if err != nil {
		var placement *ErrInsertDoesNotFit
		if errors.As(err, &placement) {
			if fillErr := sparse.fillAll(); fillErr != nil {
				return writtenOperation{}, fillErr
			}
			judgment.retryBefore, _ = start.doc.Whole()
			if repaired {
				read, readErr := treeInTransaction(txn)
				if readErr != nil && !errors.Is(readErr, ErrDocOutsideSchema) {
					return writtenOperation{}, readErr
				}
				judgment.retryBefore, judgment.unread = read.Node(), readErr
			}
		}
		return writtenOperation{}, err
	}
	if snapshots != nil && len(judgment.tableChecks) != len(snapshots) {
		return writtenOperation{}, &ErrInvalidOp{Field: "index", Reason: "table anchors changed during validation; retry"}
	}
	if err := working(); err != nil {
		return writtenOperation{}, err
	}
	batch, err = settleBatchTree(batch)
	if err != nil {
		return writtenOperation{}, err
	}
	valid, err := sparse.layout.ValidateSparseDocument(batch.tree, "UpdateDocumentBlocks")
	if err != nil {
		return writtenOperation{}, producedSchemaError(documentSchemaError(err))
	}
	runs, _ := sparse.runs(batch.tree)
	touched := sparse.touchedBlocks(batch.tree, runs)
	since := authoredClock(ctx, artifactID, txn)
	if err := recordInsertedText(ctx, artifactID, "", false, fragment, since, batch.writes, func() error {
		if err := working(); err != nil {
			return err
		}
		if sparse.census.StrictReaderRefuses() {
			whole, err := valid.Whole()
			if err != nil {
				return err
			}
			held, err := sparse.doc.Whole()
			if err != nil {
				return err
			}
			return pmdoc.UpdateEditedDocument(txn, fragment, sparse.doc, runs, whole, held)
		}
		return pmdoc.UpdateDocumentBlocks(txn, fragment, sparse.doc, runs, valid)
	}); err != nil {
		return writtenOperation{}, producedSchemaError(err)
	}
	if batch.tree, err = sparse.asStored(batch.tree, runs); err != nil {
		return writtenOperation{}, err
	}
	after, err := sparse.token()
	if err != nil {
		return writtenOperation{}, err
	}
	batch.after = after
	answer, valid, err := batch.outcome(len(ops))
	if err != nil {
		return writtenOperation{}, err
	}
	answer.UnguardedBlocks = unguarded
	judgment.batch, judgment.valid = batch, valid
	if len(txn.ChangedTypes()) == 0 {
		judgment.outcome = answer
		return writtenOperation{unchanged: true}, nil
	}
	held, missing := write.spliceInto()
	if started != nil {
		held = started
	}
	rendered, cause := spliceWritten(held, missing, sparse, batch.tree)
	if rendered == nil {
		if err := sparse.fillAll(); err != nil {
			return writtenOperation{}, err
		}
		whole, err := batch.tree.Whole()
		if err != nil {
			return writtenOperation{}, err
		}
		done := write.wholeRenderAt("writtenRendering", cause)
		write.countWholeRender()
		markdown, offsets, layout, err := documentRenderingWithLayout(whole)
		done()
		if err != nil {
			return writtenOperation{}, producedSchemaError(err)
		}
		rendered = &renderedTree{tree: whole, document: batch.tree, markdown: markdown, offsets: offsets, layout: layout, schema: layout.Schema()}
		if err := measuredEditRendering(batch.tree, markdown, layout); err != nil {
			return writtenOperation{}, err
		}
	}
	rendered.token, rendered.state, rendered.stagedLinks = after, versionStateIn(txn), batch.stagedLinks
	judgment.batch, judgment.valid = batch, valid
	judgment.before, judgment.from = sparse.markdown, sparse.layout
	judgment.written, judgment.stamped, judgment.outsideSchema = *rendered, stamped, outsideSchema
	judgment.anchors = anchorWatch{beforeSum: marksBefore, afterSum: batch.tree.AnchorMarkBytes(sparse.census), summed: true}
	prior := sparse.doc
	switch {
	case outsideSchema:
		prior = pmdoc.WholeDocument(nil)
		judgment.before, judgment.from, judgment.anchors.beforeSum = "", nil, 0
		judgment.cause = wholeCauseOutsideSchema
	case before != after:
		judgment.stored, judgment.cause = rendered.layout.StoredVerdictFromBlocks(sparse.layout, sparse.doc, batch.tree)
	}
	if judgment.cause != "" {
		if err := sparse.fillAll(); err != nil {
			return writtenOperation{}, err
		}
	}
	if before != after {
		answer.Written = batch.readBack(batch.tree, rendered.markdown, rendered.offsets)
	}
	judgment.attributes, _ = rendered.layout.TypedAttributesTree()
	judgment.priorAttributes, _ = sparse.layout.TypedAttributesTree()
	if judgment.attributes == nil || judgment.priorAttributes == nil {
		if err := sparse.fillAll(); err != nil {
			return writtenOperation{}, err
		}
		judgment.attributes, err = batch.tree.Whole()
		if err != nil {
			return writtenOperation{}, err
		}
		judgment.priorAttributes, err = sparse.doc.Whole()
		if err != nil {
			return writtenOperation{}, err
		}
	}
	if complete, err := batch.tree.Whole(); err == nil {
		rendered.tree = complete
	}
	judgment.written = *rendered
	if write.readAskBlocks == nil && len(write.updates) == 0 && !outsideSchema {
		write.readAskBlocks = renderedAskBlockIDs(sparse.doc, held)
	}
	judgment.outcome = answer
	return writtenOperation{
		rendered: *rendered, contentChanged: outsideSchema || judgment.before != rendered.markdown,
		added: addedAskBlockIDsSparse(prior, batch.tree), touched: touched,
	}, nil
}

func startTree(current pmdoc.ValidDocument, txn *crdt.Transaction) (pmdoc.ValidDocument, error) {
	if current.Node() != nil {
		return current, nil
	}
	return treeInTransaction(txn)
}

// kept for one release: stored-ask-state
func (s *Service) KeepAskBlockInStep(ctx context.Context, ask asks.Ask, actor model.Actor) error {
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
	keep := keptAskState(ask, "")
	err = s.applyLive(ctx, *ask.BlockArtifactID, actor, func(txn *crdt.Transaction, current pmdoc.ValidDocument) error {
		valid, err := startTree(current, txn)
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
		names := pmdoc.ServerAttributesInMarkdown(kept.Type)
		attributes := make(pmdoc.BlockValues, len(names))
		for _, name := range names {
			attributes[name] = kept.Attrs.Block[name]
		}
		next, err := pmdoc.SetBlockAttributes(tree, *ask.BlockID, attributes)
		if err != nil {
			return err
		}
		return pmdoc.Update(txn, txn.GetXmlFragment(fragmentName), next)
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
	rendered, capture, err := s.captureLiveTextAndAuthors(ctx, artifactID, &actor)
	if err != nil {
		return VersionResult{}, err
	}
	result, err := s.writeVersionTx(ctx, tx, artifactID, rendered, actor, &versionWrite{
		named:            true,
		summary:          new(summary),
		authors:          actorSlice(capture.authors),
		capture:          &capture,
		docUpdateVersion: rendered.head,
		removals: func(tree *pmdoc.Node) error {
			return holdRoomReadRemovals(ctx, tx, artifactID, tree, capture.roomAuthors())
		},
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

func (s *Service) registerStampedAskBlocks(ctx context.Context, room string, stamped []stampedAsk) {
	if len(stamped) == 0 {
		return
	}
	write := joinedLiveWrite(ctx, room)
	renamed := make(map[string]struct{}, len(stamped))
	for _, ask := range stamped {
		renamed[ask.minted] = struct{}{}
	}
	state := s.lockState(room)
	carried := state.carriedAskAuthors(stamped)
	s.unlockState(room, state)
	ledgerFrom(ctx).stageRenamedAsks(write, renamed, carried)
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
	history, deletes, err := historyHeadUnderDocumentLock(ctx, tx, room)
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
	if fromStore {
		if live := s.residentRoomAt(room, deletes); live != nil {
			if _, err := s.roomBehindHead(ctx, room, live, history); err != nil {
				return renderedTree{}, authorCapture{}, err
			}
		}
	}
	var read []byte
	var point roomPoint
	offHistory := false
	if !fromStore {
		if err := s.residentCursorResolved(ctx, room); err != nil {
			return renderedTree{}, authorCapture{}, err
		}
		var readErr error
		err = s.whileRoomLoads(ctx, room, func() error {
			return s.srv.Apply(ctx, room, func(live *crdt.Doc, _ func(func(*crdt.Transaction))) {
				if s.closeStaleRoom(room, s.instanceOf(live), deletes) {
					fromStore = true
					return
				}
				if cursor := s.cursorOf(live); cursor != nil && (roomOffHistory(cursor.stand(), history) || cursor.droppedRefusal()) {
					fromStore = true
					offHistory = history.generation > cursor.historyGeneration()
					return
				}
				read, point, _, readErr = s.readPoint(room, live)
				if readErr == nil && point.cursor.droppedRefusal() {
					read, point, fromStore = nil, roomPoint{}, true
				}
			})
		})
		if offHistory {
			s.catchUps.request(room, catchUpAsked)
		}
		if readErr != nil {
			return renderedTree{}, authorCapture{}, readErr
		}
		if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
			return renderedTree{}, authorCapture{}, fmt.Errorf("warm live document: %w", err)
		}
	}
	if !fromStore {
		if err := ledgerFrom(ctx).flushThrough(ctx, tx, room, point); err != nil {
			return renderedTree{}, authorCapture{}, err
		}
	}
	render := func() (renderedTree, error) {
		return renderStorable(ctx, tx, room, func(source **versionState) (*pmdoc.Node, error) {
			if fromStore {
				return s.storedWithUpdatesState(ctx, room, nil, source)
			}
			return stateTreeSource(read, source)
		})
	}
	rendered, err := render()
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	stored, err := transactionHistoryHead(ctx, tx, room)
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
	rendered.head, rendered.again = &stored.head, render
	return rendered, capture, nil
}

func renderStorable(ctx context.Context, tx pgx.Tx, artifactID string, read func(source **versionState) (*pmdoc.Node, error)) (renderedTree, error) {
	schema := pmdoc.ServedSchema()
	var source *versionState
	tree, err := read(&source)
	if err != nil {
		return renderedTree{}, err
	}
	storable, err := storableVersionTree(ctx, tx, artifactID, tree)
	if err != nil {
		return renderedTree{}, err
	}
	return renderedStorable(tree, storable, source, schema)
}

func renderedStorable(read, storable *pmdoc.Node, source *versionState, schema pmdoc.Schema) (renderedTree, error) {
	markdown, offsets, layout, err := documentRenderingWithLayout(storable)
	if err != nil {
		return renderedTree{}, err
	}
	return renderedTree{tree: storable, markdown: markdown, offsets: offsets, layout: layout, schema: schema, state: source.withTransformed(read, storable), otherTree: storable != read}, nil
}

func storableVersionTree(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node) (*pmdoc.Node, error) {
	// kept for one release: stored-ask-state
	withAsk, err := keptAskBlocks(ctx, tx, artifactID, tree)
	if err != nil {
		return tree, err
	}
	return withAskBlocks(tree, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
		return strippedVersionAsk(node, withAsk)
	}), nil
}

func strippedVersionAsk(node *pmdoc.Node, withAsk map[string]bool) (*pmdoc.Node, bool) {
	taken := attributesOf(node)
	strip := withoutStoredAskAttributes
	if withAsk[node.ID()] {
		strip = withoutUnkeptAskAttributes
	}
	if !strip(taken) {
		return node, false
	}
	copied := *node
	copied.Attrs = taken.Attrs
	return &copied, true
}

func (s *Service) storableSparseRendering(ctx context.Context, tx pgx.Tx, room string, write *liveWrite, rendered renderedTree) (renderedTree, error) {
	facts, held := rendered.layout.TypedFactsTree()
	if !held {
		return renderedTree{}, fmt.Errorf("%w: document %s's sparse version needs complete ask source facts", ErrServiceUnavailable, room)
	}
	if !holdsStoredAskAttribute(facts) {
		return rendered, nil
	}
	withAsk, err := keptAskBlocks(ctx, tx, room, facts)
	if err != nil {
		return renderedTree{}, err
	}
	var wanted []string
	pmdoc.Walk(facts, func(node *pmdoc.Node) bool {
		if pmdoc.TypeWaitsOnPerson(node.Type) {
			if _, changed := strippedVersionAsk(node, withAsk); changed {
				wanted = append(wanted, node.ID())
			}
		}
		return true
	})
	if len(wanted) == 0 {
		return rendered, nil
	}
	changed := map[int]*pmdoc.Node{}
	var token string
	err = s.readRendered(ctx, write, func(txn *crdt.Transaction) error {
		fragment := txn.GetXmlFragment(fragmentName)
		finder := pmdoc.NewLiveFinder(txn, fragment)
		tops := map[int]struct{}{}
		for _, id := range wanted {
			index, found, err := finder.BlockIndex(id, false)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("%w: document %s's stored ask %q has no source holder", ErrServiceUnavailable, room, id)
			}
			tops[index] = struct{}{}
		}
		var readErr error
		fragment.EachChild(func(index int, child crdt.XMLNode) bool {
			if _, wanted := tops[index]; !wanted {
				return true
			}
			block, read := rendered.document.Block(index)
			if !read {
				element, ok := child.(*crdt.YXmlElement)
				if !ok {
					readErr = fmt.Errorf("%w: stored ask holder %d is not an element", pmdoc.ErrSchema, index)
					return false
				}
				block, readErr = pmdoc.ReadBlockInTransaction(txn, element)
				if readErr != nil {
					return false
				}
				if readErr = rendered.document.Fill(index, block); readErr != nil {
					return false
				}
				block, _ = rendered.document.Block(index)
				write.blockWork().readBlock(block.ID())
				if readErr = rendered.layout.MeasureBlock(rendered.markdown, index, block); readErr != nil {
					return false
				}
			}
			next, took := withBlocksOfTypeChanged(block, pmdoc.TypeWaitsOnPerson, func(node *pmdoc.Node) (*pmdoc.Node, bool) {
				return strippedVersionAsk(node, withAsk)
			})
			if took {
				changed[index] = next
			}
			return true
		})
		if readErr != nil {
			return readErr
		}
		indexes := make([]int, 0, len(changed))
		for index := range changed {
			indexes = append(indexes, index)
		}
		slices.Sort(indexes)
		blocks := make([]*pmdoc.Node, len(indexes))
		for at, index := range indexes {
			blocks[at] = changed[index]
		}
		token, readErr = pmdoc.StreamDocumentToken(txn, fragment, indexes, blocks)
		return readErr
	})
	if err != nil || len(changed) == 0 {
		return rendered, err
	}
	after := rendered.document.Replacing(changed)
	var runs []pmdoc.BlockRun
	for index := range rendered.document.Blocks() {
		edit := pmdoc.BlockKept
		if _, replaced := changed[index]; replaced {
			edit = pmdoc.BlockChanged
		}
		runs = pmdoc.AppendBlockRun(runs, edit, 1)
	}
	markdown, offsets, layout, ok, cause, _ := rendered.layout.AgentSplice(rendered.markdown, rendered.offsets, runs, func(index int) (*pmdoc.Node, error) {
		block, read := after.Block(index)
		if !read {
			return nil, pmdoc.ErrStandIn
		}
		return block, nil
	}, nil)
	if !ok {
		valid, err := s.readRenderedTree(ctx, write)
		if err != nil {
			return renderedTree{}, err
		}
		whole := pmdoc.WholeDocument(valid.Node()).Replacing(changed)
		tree, err := whole.Whole()
		if err != nil {
			return renderedTree{}, err
		}
		done := write.wholeRenderAt("stored ask attributes", cause)
		write.countWholeRender()
		markdown, offsets, layout, err = documentRenderingWithLayout(tree)
		done()
		if err != nil {
			return renderedTree{}, err
		}
		after = whole
	}
	transformed := make([]int, 0, len(changed))
	for index := range changed {
		transformed = append(transformed, index)
	}
	slices.Sort(transformed)
	return renderedTree{document: after, markdown: markdown, offsets: offsets, layout: layout, schema: rendered.schema, state: rendered.state.withOrdinals(transformed), token: token, otherTree: true}, nil
}

// kept for one release: stored-ask-state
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
	_, err := s.joinRead(ctx, room)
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
	render := func() (renderedTree, error) {
		return renderStorable(ctx, tx, room, func(source **versionState) (*pmdoc.Node, error) {
			valid, err := s.readForkTree(ctx, write)
			*source = write.versionState
			return valid.Node(), err
		})
	}
	rendered, reused := s.reuseRendering(write, "capture")
	switch {
	case !reused:
		rendered, err = render()
	case rendered.tree == nil:
		rendered, err = s.storableSparseRendering(ctx, tx, room, write, rendered)
	default:
		var storable *pmdoc.Node
		if storable, err = storableVersionTree(ctx, tx, room, rendered.tree); err == nil && storable != rendered.tree {
			rendered, err = renderedStorable(rendered.tree, storable, rendered.state, rendered.schema)
		}
	}
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	rendered.again = render
	return rendered, capture, nil
}

func (s *Service) storedTree(ctx context.Context, artifactID string) (*pmdoc.Node, error) {
	return s.storedWithUpdates(ctx, artifactID, nil)
}

func (s *Service) storedWithUpdates(ctx context.Context, artifactID string, unstored []byte) (*pmdoc.Node, error) {
	return s.storedWithUpdatesState(ctx, artifactID, unstored, nil)
}

func (s *Service) storedWithUpdatesState(ctx context.Context, artifactID string, unstored []byte, source **versionState) (*pmdoc.Node, error) {
	var loaded LoadedDocument
	err := whileLoading(ctx, func() (err error) {
		loaded, err = s.persistence.LoadDocument(ctx, artifactID)
		return err
	})
	if err != nil {
		if store.ClientLeft(ctx, err) {
			return nil, clientEndedLoad(ctx, err)
		}
		if errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, errWaitingTransaction) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	s.requestOlderRoomCatchUp(artifactID, loaded.Generation)
	doc := loaded.Doc
	if doc == nil {
		doc = newDocumentCopy()
	}
	if len(unstored) > 0 {
		if err := crdt.ApplyUpdateV1(doc, unstored, nil); err != nil {
			return nil, fmt.Errorf("%w: merge a room's not-yet-stored updates into the stored document: %w", ErrServiceUnavailable, err)
		}
	}
	tree, err := treeOf(doc)
	if err != nil {
		return nil, err
	}
	if source != nil {
		*source = versionStateOf(doc)
	}
	return tree, nil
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
	return newestVersionRow(ctx, tx, artifactID)
}

func newestVersionRow(ctx context.Context, q versions.Querier, artifactID string) (latestVersionRow, error) {
	metadata, stored, docUpdateVersion, err := versions.Newest(ctx, q, artifactID)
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

// ChangedSinceVersion reports whether a document that reads as markdown has content that its latest
// version does not hold, by the rule on which a settlement writes a version. Read the text first: an
// edit that only the document's open room holds counts too.
func (s *Service) ChangedSinceVersion(ctx context.Context, artifactID, markdown string) (bool, error) {
	changed, err := s.editedSinceVersion(ctx, artifactID)
	if err != nil || !changed {
		return false, err
	}
	latest, err := newestVersionRow(ctx, s.store.Pool, artifactID)
	if err != nil {
		return false, err
	}
	return !latest.holds(markdown), nil
}

func (s *Service) editedSinceVersion(ctx context.Context, artifactID string) (bool, error) {
	if live := s.srv.GetDoc(artifactID); live != nil && len(s.unstoredSnapshot(artifactID, live)) > 0 {
		return true, nil
	}
	var changed bool
	if err := s.store.Pool.QueryRow(ctx, `
		select exists(
			select 1 from doc_updates
			where artifact_id = $1 and content_changed and version > (
				select doc_update_version from artifact_versions where artifact_id = $1 order by number desc limit 1
			)
		)
	`, artifactID).Scan(&changed); err != nil {
		return false, fmt.Errorf("check content updates since the latest version: %w", err)
	}
	return changed, nil
}

type versionWriteResult struct {
	version model.Version
	changes model.ReferenceChanges
	blocks  graphstore.Uncaused
}

type stagedVersion struct {
	rendered renderedTree
	stamp    RenderStamp
	since    int
}

type renderedTree struct {
	tree     *pmdoc.Node
	document *pmdoc.SparseDocument
	markdown string
	offsets  []pmdoc.BlockOffset
	layout   *pmdoc.Layout
	schema   pmdoc.Schema
	state    *versionState
	token    string
	head     *int64
	again    func() (renderedTree, error)

	otherTree    bool
	droppedLinks int
	stagedLinks  int
}

func (r renderedTree) sparseDocument() *pmdoc.SparseDocument {
	if r.document != nil {
		return r.document
	}
	return pmdoc.WholeDocument(r.tree)
}

func (s *Service) writeVersionTx(ctx context.Context, tx pgx.Tx, artifactID string, rendered renderedTree, actor model.Actor, spec *versionWrite) (versionWriteResult, error) {
	staged := spec.staged
	if staged == nil {
		made, err := s.stageVersion(ctx, artifactID, rendered, spec.removals)
		if err != nil {
			return versionWriteResult{}, err
		}
		staged = &made
	}
	rendered = staged.rendered
	markdown, tree := rendered.markdown, rendered.tree
	taskSource := tree
	if taskSource == nil {
		var held bool
		taskSource, held = rendered.layout.TypedAttributesTree()
		if !held {
			return versionWriteResult{}, fmt.Errorf("%w: document %s's task starts need complete source attributes", ErrServiceUnavailable, artifactID)
		}
	}
	runs, err := prepareVersionTaskRuns(ctx, tx, artifactID, planTaskIDs(taskSource))
	if err != nil {
		return versionWriteResult{}, err
	}
	version, err := queueVersionInsert(ctx, tx, artifactID, markdown, spec.authors, spec.named, spec.summary, spec.docUpdateVersion, staged.stamp, staged.since, runs)
	if err != nil {
		return versionWriteResult{}, err
	}
	progress, counted := rendered.layout.TasksRecorded()
	if !counted {
		if tree == nil {
			return versionWriteResult{}, fmt.Errorf("%w: document %s's task progress has no complete measurements", ErrServiceUnavailable, artifactID)
		}
		progress = pmdoc.CountTasks(tree)
	}
	if err := recordTaskProgress(ctx, tx, artifactID, progress); err != nil {
		return versionWriteResult{}, err
	}
	if err := recordVersionRows(ctx, tx, artifactID, version.Number, markdown, rendered.sparseDocument(), rendered.layout, rendered.state); err != nil {
		return versionWriteResult{}, err
	}
	changes, blocks, err := s.indexDocument(ctx, tx, artifactID, version.Number, version.CreatedAt, markdown, rendered, spec.settled, spec.deferBlockIndex)
	if err != nil {
		return versionWriteResult{}, err
	}
	if !spec.closedIssue {
		if err := moveApprovalAsk(ctx, tx, s.events, artifactID, version, versions.Stored{Text: markdown}, tree, actor, spec.keptEditor, spec.settlement); err != nil {
			return versionWriteResult{}, err
		}
		if err := s.carryApproval(ctx, tx, artifactID, version, rendered, spec.steps, eventSink(ctx)); err != nil {
			return versionWriteResult{}, err
		}
	}
	if live := joinedLiveWrite(ctx, artifactID); live == nil || live.anchorsTree != tree || live.anchorsDocument != rendered.document {
		if err := s.refreshAnchorsOf(ctx, tx, artifactID, rendered.sparseDocument(), actor, "", spec.settlement, false); err != nil {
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

func (s *Service) stageVersion(ctx context.Context, artifactID string, rendered renderedTree, removals func(tree *pmdoc.Node) error) (stagedVersion, error) {
	return underDocumentSchema(ctx, artifactID, func() (stagedVersion, error) {
		made := rendered
		if made.schema != pmdoc.ServedSchema() {
			var err error
			if made, err = rendered.again(); err != nil {
				return stagedVersion{}, err
			}
			made.head = rendered.head
		}
		if made.layout == nil {
			whole, err := made.sparseDocument().Whole()
			if err != nil {
				write := joinedLiveWrite(ctx, artifactID)
				if write == nil {
					return stagedVersion{}, err
				}
				valid, readErr := s.readRenderedTree(ctx, write)
				if readErr != nil {
					return stagedVersion{}, readErr
				}
				whole = valid.Node()
			}
			made.tree, made.document, made.token = whole, pmdoc.WholeDocument(whole), ""
			made.markdown, made.offsets, made.layout, err = documentRenderingWithLayout(made.tree)
			if err != nil {
				return stagedVersion{}, err
			}
		}
		if removals != nil {
			if err := removals(made.tree); err != nil {
				return stagedVersion{}, err
			}
		}
		return s.stampedVersion(artifactID, made)
	})
}

func (s *Service) stampedVersion(artifactID string, made renderedTree) (stagedVersion, error) {
	if !made.layout.BlocksMeasured() && !made.layout.HoldsDocumentTotals() {
		measured, err := made.schema.MeasureOwnedTotals(made.layout, made.markdown, func(index int) (*pmdoc.Node, error) {
			block, read := made.sparseDocument().Block(index)
			if !read {
				return nil, fmt.Errorf("%w: version measurement needs unread block %d", pmdoc.ErrStandIn, index)
			}
			return block, nil
		})
		if err != nil {
			return stagedVersion{}, err
		}
		made.layout = measured
	}
	since, err := made.layout.Since(made.sparseDocument())
	if err != nil {
		return stagedVersion{}, err
	}
	stamp := renderedStampOf(s.logger, artifactID, made)
	stamp.otherTree = made.otherTree
	return stagedVersion{rendered: made, stamp: stamp, since: since}, nil
}

func prepareVersionTaskRuns(ctx context.Context, tx pgx.Tx, artifactID string, ids []string) (versionTaskRuns, error) {
	if len(ids) == 0 {
		return versionTaskRuns{starts: map[string]int{}}, nil
	}
	var runs versionTaskRuns
	var pending *map[string]int
	if ledger := queueFor(ctx, tx); ledger != nil {
		if number, numbered := ledger.numbers[artifactID]; numbered {
			runs.number = number + 1
			if previous, queued := ledger.latest[artifactID]; queued && previous.Number == number {
				pending = &previous.taskRunStarts
			}
		}
	}
	if runs.number == 0 {
		previous, _, err := latestStoredVersion(ctx, tx, artifactID)
		if err != nil {
			return versionTaskRuns{}, err
		}
		runs.number = previous + 1
	}
	starts, err := versions.TaskRunStartsForWrite(ctx, tx, artifactID, runs.number, ids, pending)
	if err != nil {
		return versionTaskRuns{}, fmt.Errorf("read task run starts for document %s version %d: %w", artifactID, runs.number, err)
	}
	runs.starts = starts
	return runs, nil
}

func queueVersionInsert(ctx context.Context, tx pgx.Tx, artifactID, markdown string, authors []model.Actor, named bool, summary *string, docUpdateVersion *int64, stamp RenderStamp, schemaVersion int, runs versionTaskRuns) (model.Version, error) {
	number, createdAt, err := versionSlot(ctx, tx, artifactID)
	if err != nil {
		return model.Version{}, err
	}
	var cursor int64
	if docUpdateVersion != nil {
		cursor = *docUpdateVersion
	} else {
		stored, err := transactionHistoryHead(ctx, tx, artifactID)
		if err != nil {
			return model.Version{}, err
		}
		cursor = stored.head
	}
	if runs.number != 0 && runs.number != number {
		return model.Version{}, fmt.Errorf("queue document %s version %d: task runs were prepared for version %d", artifactID, number, runs.number)
	}
	ledger := queueFor(ctx, tx)
	version, insert, err := versionInsert(artifactID, markdown, authors, number, createdAt, named, summary, cursor, stamp, schemaVersion, runs.starts)
	if err != nil {
		return model.Version{}, err
	}
	if err := write(ctx, tx, insert); err != nil {
		return model.Version{}, err
	}
	if ledger != nil {
		ledger.queuedVersion(artifactID, latestVersionRow{
			Version: version, markdown: markdown, docUpdateVersion: cursor, rendererVersion: stamp.Renderer,
			schemaVersion: schemaVersion, taskRunStarts: runs.starts,
		})
	}
	return version, nil
}

func versionInsert(artifactID, markdown string, authors []model.Actor, number int, createdAt time.Time, named bool, summary *string, docUpdateVersion int64, stamp RenderStamp, schemaVersion int, taskRunStarts map[string]int) (model.Version, writequeue.Step, error) {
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
		Args:          []any{artifactID, number, encodedAuthors, named, summary, docUpdateVersion, createdAt, stamp.Token, stamp.Renderer, stamp.otherTree},
		Markdown:      markdown,
		SchemaVersion: schemaVersion,
		SchemaDigest:  stamp.schema,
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

// PreviewEdit runs the same structural operations and guard checks as ApplyOps
// on a read-only tree. It returns the canonical before and proposed renderings.
func (s *Service) PreviewEdit(ctx context.Context, artifactID string, ops []model.EditOp, base model.EditPrecondition) (before, after, token string, err error) {
	return previewUnderOneSchema(ctx, func() (string, string, string, error) {
		return s.previewEdit(ctx, artifactID, ops, base)
	})
}

func (s *Service) previewEdit(ctx context.Context, artifactID string, ops []model.EditOp, base model.EditPrecondition) (before, after, token string, err error) {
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
	batch, _, err := applyGuardedBatch(newBatchTree(tree), ops, base, nil, token, s.stillWorkingIn(ctx))
	if err != nil {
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
	proposed, err := batch.tree.Whole()
	if err != nil {
		return "", "", "", err
	}
	after, err = renderTree(proposed)
	return before, after, token, err
}

// PreviewSuggestion resolves the quote and uses Accept's splice on a read-only
// tree. The mark and replacement are not written.
func (s *Service) PreviewSuggestion(ctx context.Context, artifactID, quote, replacement string, occurrence *int) (before, after, token string, err error) {
	return previewUnderOneSchema(ctx, func() (string, string, string, error) {
		return s.previewSuggestion(ctx, artifactID, quote, replacement, occurrence)
	})
}

func (s *Service) previewSuggestion(ctx context.Context, artifactID, quote, replacement string, occurrence *int) (before, after, token string, err error) {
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
	next, err := acceptedSuggestionTree(valid, match, "", pmdoc.LineFeeds(replacement), pmdoc.NewWriteBudget())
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

type preview struct{ before, after, token string }

func previewUnderOneSchema(ctx context.Context, render func() (string, string, string, error)) (before, after, token string, err error) {
	shown, err := underOneSchema(ctx, func(context.Context, pmdoc.Schema) (preview, error) {
		var shown preview
		var err error
		shown.before, shown.after, shown.token, err = render()
		return shown, err
	})
	return shown.before, shown.after, shown.token, err
}
