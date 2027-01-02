package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//carry:part version_writes.go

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
	tx             pgx.Tx
	write          *liveWrite
	fork           *crdt.Doc
	step           *liveStep
	read           forkReadMark
	updates        [][]byte
	recorded       bool
	panicked       bool
	capRebuild     capRebuildKind
	decidedComment string
	settled        *settledPlaces
	logger         *slog.Logger
	marksAlone     bool
}

func (s *Service) openLiveOperation(ctx context.Context, artifactID string, steps bool) (liveOperation, error) {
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
	if steps {
		step, err := s.openStep(ctx, write)
		if err != nil {
			return liveOperation{}, err
		}
		if step != nil {
			return liveOperation{tx: tx, write: write, step: step, read: write.forkRead, logger: s.logger}, nil
		}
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
	op.write.addedAskBlockIDs, op.write.newAskBlockIDs, op.write.renamedAskBlockIDs, op.write.carriedAskAuthors = nil, nil, nil, nil
}

func (op *liveOperation) change(mutate func() error) (*marginWatch, error) {
	op.write.prepared = markedTree{}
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

func (s *Service) treeAfterWrite(op *liveOperation, edit *batchWrite, wroteOnce bool) (pmdoc.ValidDocument, error) {
	if edit != nil && edit.edited.Node() != nil && wroteOnce {
		return edit.edited, nil
	}
	return s.readForkTree(op.fork)
}

func (s *Service) recordLiveOperation(ctx context.Context, op *liveOperation, actor model.Actor, rendered *pmdoc.RenderedDocument, contentChanged bool, rendering publishedRendering) error {
	var update []byte
	var version persistence.Version
	var refusal error
	if op.step == nil {
		if needsDecodeCapCheck(op.fork) {
			op.fork = op.write.joinTypedText()
		}
		refusal = refuseUndecodable(op.fork)
	}
	if refusal != nil {
		if op.capRebuild == capRebuildNone {
			return refusal
		}
		var err error
		if update, version, err = s.rebuildUpload(ctx, op, rendered.Tree); err != nil {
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
		if op.marksAlone {
			if err := write(ctx, op.tx, func(b *store.WriteBatch) error {
				b.Queue("move the reading of a document past a mark", moveReadingStatement, op.write.artifactID, int64(version))
				return nil
			}); err != nil {
				return err
			}
		}
	}
	if len(op.write.versions) == 0 {
		s.hooks.parkAfterFirstAppend(s.logger, op.write.artifactID)
	}
	if err := s.refuseFailedRoom(op.write.artifactID, op.write.state); err != nil {
		return err
	}
	op.write.rendered, op.write.renderingStored = rendered, true
	quoteStays := op.settled != nil && !contentChanged
	if err := s.refreshAnchorsOf(ctx, op.tx, op.write.artifactID, rendered.Tree, actor, anchorRefreshing{
		decidedComment: op.decidedComment, settled: op.settled, quoteStays: quoteStays,
	}); err != nil {
		return fmt.Errorf("refresh transactional document anchors: %w", err)
	}
	if !quoteStays {
		op.write.anchorsTree = rendered.Tree
	}
	op.write.updates = append(op.write.updates, update)
	op.write.versions = append(op.write.versions, version)
	op.write.renderings = append(op.write.renderings, rendering)
	op.recorded = true
	return nil
}

func (s *Service) applyLive(ctx context.Context, artifactID string, actor model.Actor, mutate func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error) error {
	return s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{}, withoutPrevious(mutate))
}

type liveMutation func(doc *crdt.Doc, current pmdoc.ValidDocument, previous func() (*pmdoc.RenderedDocument, error), transact func(func(*crdt.Transaction))) error

func withoutPrevious(mutate func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) error) liveMutation {
	return func(doc *crdt.Doc, current pmdoc.ValidDocument, _ func() (*pmdoc.RenderedDocument, error), transact func(func(*crdt.Transaction))) error {
		return mutate(doc, current, transact)
	}
}

func startTree(current pmdoc.ValidDocument, doc *crdt.Doc) (pmdoc.ValidDocument, error) {
	if current.Node() != nil {
		return current, nil
	}
	return treeOfUnshared(doc)
}

type liveWriteOptions struct {
	rendered       *renderedTree
	stamp          *RenderStamp
	capRebuild     capRebuildKind
	readSaved      func(*crdt.Snapshot, pmdoc.ValidDocument, bool) error
	refuse         *batchWrite
	decidedComment string
	asRead         **pmdoc.Node
	marksAlone     *bool
	inStep         func(op *liveOperation, current pmdoc.ValidDocument, previous func() (*pmdoc.RenderedDocument, error)) error
}

func (s *Service) applyLiveOperation(ctx context.Context, artifactID string, actor model.Actor, opts liveWriteOptions, mutate liveMutation) error {
	op, err := s.openLiveOperation(ctx, artifactID, opts.inStep != nil)
	if err != nil {
		return err
	}
	defer op.abandon()
	op.capRebuild = opts.capRebuild
	op.decidedComment = opts.decidedComment
	again := false
	made, err := underDocumentSchema(ctx, artifactID, func() (writtenOperation, error) {
		if again {
			if err := s.reforkLiveOperation(ctx, &op); err != nil {
				return writtenOperation{}, err
			}
		}
		again = true
		return s.runInSteps(ctx, &op, func() (writtenOperation, error) {
			return s.runLiveOperation(ctx, &op, actor, opts, mutate)
		})
	})
	op.write.forkRendering = nil
	if err != nil {
		return err
	}
	if made.unchanged {
		return websocket.ErrNoChanges
	}
	if op.write.readTree == nil {
		op.write.readTree = made.readTree
	}
	op.settled = made.places
	contentChanged, added := made.contentChanged, made.added
	op.marksAlone = opts.marksAlone != nil && *opts.marksAlone
	if err := s.refuseChangedBefore(ctx, op.tx, &op, made.written); err != nil {
		return err
	}
	if err := s.recordLiveOperation(ctx, &op, actor, made.rendered, contentChanged, made.rendering); err != nil {
		return err
	}
	op.write.written = made.written
	s.logDroppedImageLinks(artifactID, made.droppedLinks)
	s.logExcusedBlocks(artifactID, made.excused)
	if contentChanged && !isLifecycleWrite(ctx) {
		s.creditLiveWrite(op.write, actor)
		maps.DeleteFunc(added, func(id string, _ struct{}) bool {
			_, excluded := op.write.renamedAskBlockIDs[id]
			return excluded
		})
		mergeInto(&op.write.addedAskBlockIDs, added)
		mergeInto(&op.write.newAskBlockIDs, made.newAsks)
	}
	return nil
}

func (s *Service) reforkLiveOperation(ctx context.Context, op *liveOperation) error {
	if op.step != nil {
		return s.reopenOperation(ctx, op, true, "")
	}
	op.write.releaseFork()
	op.updates, op.panicked = nil, false
	fork, err := s.forkLive(ctx, op.write)
	if errors.Is(err, errForkReleased) && !op.write.finished {
		fork, err = s.forkFromTransaction(ctx, op.write)
	}
	if err != nil {
		return err
	}
	op.fork, op.read = fork, op.write.forkRead
	return nil
}

func (s *Service) runLiveOperation(ctx context.Context, op *liveOperation, actor model.Actor, opts liveWriteOptions, mutate liveMutation) (writtenOperation, error) {
	fork, write := op.fork, op.write
	if opts.asRead != nil {
		*opts.asRead = nil
	}
	if opts.refuse != nil {
		opts.refuse.edited = pmdoc.ValidDocument{}
	}
	read := write.prepared
	var startErr error
	if read.tree.Node() == nil {
		read, startErr = s.readMarkedTree(fork)
	}
	if startErr != nil && !errors.Is(startErr, ErrDocOutsideSchema) {
		return writtenOperation{}, startErr
	}
	before := read.tree
	recorded := write.written
	if recorded == nil && op.step == nil {
		recorded = pmdoc.ReadBlocks(fork.GetXmlFragment(fragmentName), before.Node())
	}
	var readTree *pmdoc.Node
	var places *settledPlaces
	var stored *crdt.Snapshot
	if opts.readSaved != nil {
		stored = crdt.CaptureSnapshot(fork)
	}
	if startErr == nil && len(write.updates) == 0 {
		readTree = before.Node()
		if opts.capRebuild != capRebuildUpload {
			var err error
			if before, places, err = s.placeOnFork(ctx, op, before); err != nil {
				return writtenOperation{}, err
			}
			if places != nil && opts.asRead != nil {
				*opts.asRead = readTree
			}
		}
	}
	placed := len(op.updates)
	started := s.renderingBefore(write, before, read.schema, startErr)
	start := func() error {
		_, err := started()
		return err
	}
	var margin *marginWatch
	var mutateErr error
	if op.step != nil {
		mutateErr = op.changeInStep(func() error { return opts.inStep(op, before, started) })
	} else {
		margin, mutateErr = op.change(func() error {
			return mutate(fork, before, started, func(inner func(*crdt.Transaction)) { fork.Transact(inner) })
		})
	}
	if mutateErr != nil {
		return writtenOperation{}, joinedSchemaError(s.qualifyPlacementRetries(ctx, op.tx, write.artifactID, before.Node(), opts.refuse, actor, func() (string, error) {
			was, err := started()
			if err != nil {
				return "", err
			}
			return was.Markdown, nil
		}, op.refuseUnwritable, mutateErr), start)
	}
	if len(op.updates) == placed {
		if opts.readSaved != nil {
			if err := opts.readSaved(stored, read.tree, false); err != nil {
				return writtenOperation{}, err
			}
		}
		return writtenOperation{unchanged: true}, nil
	}
	s.serviceSeams.runAfterLiveChange()
	schema := pmdoc.ServedSchema()
	tree, err := s.treeAfterWrite(op, opts.refuse, len(op.updates) == placed+1)
	var written renderedTree
	if err == nil {
		written, err = writtenRendering(opts.rendered, tree)
	}
	if err != nil {
		return writtenOperation{}, joinedSchemaError(err, start)
	}
	if opts.readSaved != nil {
		if err := opts.readSaved(crdt.CaptureSnapshot(fork), tree, true); err != nil {
			return writtenOperation{}, err
		}
	}
	contentChanged, weighedFrom := true, (*pmdoc.Node)(nil)
	was, err := started()
	if err != nil && !errors.Is(err, ErrDocOutsideSchema) {
		return writtenOperation{}, err
	}
	var beforeMarkdown string
	if err == nil {
		beforeMarkdown = was.Markdown
	}
	unchanged := beforeMarkdown == written.markdown
	if unchanged {
		written.markdown = beforeMarkdown
		if err == nil && opts.marksAlone != nil && *opts.marksAlone {
			written.layout = written.layout.WithReading(was.Layout.Reading())
		}
	}
	if err == nil {
		contentChanged, weighedFrom = !unchanged, before.Node()
	}
	var added, newAsks map[string]struct{}
	if contentChanged {
		added, newAsks = addedAskBlockIDs(before.Node(), tree.Node())
	}
	if was := anchoredMarkSplits(before.Node()); len(was) > 0 {
		removed, err := recordRemovedMarkBlocks(nil, before.Node(), was, anchoredMarkSplits(tree.Node()))
		if err != nil {
			return writtenOperation{}, err
		}
		ledgerFrom(ctx).stageRemovedMarks(write, removed)
	}
	judge := func(previous, written renderedTree) ([]pmdoc.StoredMisread, error) {
		return s.refuseWrittenTree(ctx, op.tx, write.artifactID, growth{before: previous.markdown, after: written.markdown, unchanged: previous.markdown == written.markdown, margin: margin, anchors: anchorWatch{before: previous.tree, after: written.tree}, serverState: func() bool {
			return previous.tree != nil && written.tree.EqualOutsideServerState(previous.tree)
		}}, was, written, opts.refuse)
	}
	previous := renderedTree{tree: weighedFrom, markdown: beforeMarkdown}
	if opts.rendered != nil {
		written.droppedLinks = opts.rendered.droppedLinks
	}
	excused, err := judge(previous, written)
	if err != nil {
		working := s.stillWorkingIn(ctx)
		if opts.refuse != nil {
			working = opts.refuse.working
		}
		if previous, written, err = op.dropImageLinks(err, previous, written, opts.rendered, working); err != nil {
			return writtenOperation{}, err
		}
		if err := working(); err != nil {
			return writtenOperation{}, err
		}
		if excused, err = judge(previous, written); err != nil {
			return writtenOperation{}, err
		}
		contentChanged = weighedFrom == nil || beforeMarkdown != written.markdown
		if opts.refuse != nil {
			if err := opts.refuse.answerWithoutImageLinks(); err != nil {
				return writtenOperation{}, err
			}
		}
	}
	if opts.refuse != nil {
		written.layout = written.layout.WithReading(opts.refuse.reading)
	}
	if opts.stamp != nil {
		*opts.stamp = renderStampOf(s.logger, write.artifactID, written, schema)
	}
	made := writtenOperation{rendered: &pmdoc.RenderedDocument{Tree: written.tree, Token: written.token, Markdown: written.markdown, Offsets: written.offsets, Layout: written.layout, Schema: schema}, droppedLinks: written.droppedLinks, contentChanged: contentChanged, added: added, newAsks: newAsks, excused: excused, readTree: readTree, places: places}
	if made.written = recorded; op.step != nil {
		if made.written = op.step.blocks; made.written.Empty() {
			s.log().Error("dispatch: refuse an edit that changed an open document and names no changed block", "room", write.artifactID)
			return writtenOperation{}, fmt.Errorf("edit the open document %s: %w", write.artifactID, pmdoc.ErrUnreadBlocks)
		}
	} else if opts.marksAlone == nil || !*opts.marksAlone {
		made.written = recorded.With(fork.GetXmlFragment(fragmentName), before.Node(), written.tree)
	}
	if op.read.warm() {
		made.rendering = publishedRendering{forkReadMark: op.read, tree: written.tree, rendered: layoutRenderingWith(schema, written.markdown, written.offsets, written.layout), forkVector: op.vector()}
	}
	return made, nil
}

func (op *liveOperation) vector() crdt.StateVector {
	if op.step != nil {
		return op.step.vector
	}
	return op.fork.StateVector()
}

type writtenOperation struct {
	rendered       *pmdoc.RenderedDocument
	droppedLinks   int
	contentChanged bool
	unchanged      bool
	added          map[string]struct{}
	newAsks        map[string]struct{}
	excused        []pmdoc.StoredMisread
	rendering      publishedRendering
	readTree       *pmdoc.Node
	places         *settledPlaces
	written        *pmdoc.WrittenBlocks
}

func (s *Service) refuseWrittenTree(ctx context.Context, tx pgx.Tx, artifactID string, g growth, before *pmdoc.RenderedDocument, written renderedTree, judge *batchWrite) ([]pmdoc.StoredMisread, error) {
	judged := judge != nil && !g.unchanged
	if judge != nil {
		judge.reading = pmdoc.TextReading{}
	}
	if judged {
		judge.reading = judge.readChanges(before, written)
		g.measured = func() pmdoc.DocumentSize { return judge.measure(written) }
	}
	if err := refuseGrowth(g); err != nil {
		return nil, err
	}
	prior := g.anchors.before
	var excused []pmdoc.StoredMisread
	if judged {
		var err error
		excused, err = judge.judgeStored(prior != nil, g.before, written)
		if err != nil {
			return nil, err
		}
	}
	if err := refuseWrittenBlocks(ctx, tx, artifactID, written.tree, prior, written.offsets); err != nil {
		return nil, err
	}
	return excused, nil
}

// refuseWrittenBlocks holds the blocks that a write introduces to each rule for them. An owed index is answered
// after every other refusal, since that answer asks for the same write again.
func refuseWrittenBlocks(ctx context.Context, tx pgx.Tx, artifactID string, tree, prior *pmdoc.Node, offsets []pmdoc.BlockOffset) error {
	checks := checkBlockNodes(tree)
	introduced := introducedCIChecks(checks, prior)
	if err := refuseCICheckText(introduced); err != nil {
		return err
	}
	if err := refuseCheckBranches(checks, prior); err != nil {
		return err
	}
	owed, err := refuseBlockPointers(ctx, tx, artifactID, tree, prior, offsets)
	if err != nil {
		return err
	}
	if err := refuseCICheckBlocks(ctx, tx, artifactID, tree, introduced); err != nil {
		return err
	}
	if err := refuseReadingsWithoutAnswers(ctx, tx, artifactID, tree, prior); err != nil {
		return err
	}
	if owed != nil {
		return owed
	}
	return nil
}

func (s *Service) qualifyPlacementRetries(ctx context.Context, tx pgx.Tx, artifactID string, before *pmdoc.Node, write *batchWrite, actor model.Actor, previous func() (string, error), unwritable func(valid pmdoc.ValidDocument, held *pmdoc.Node) error, err error) error {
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
			removal := model.RemovalNeedsNoToken
			working := stillWorking(notInTransaction)
			if write != nil {
				precondition, removal, working = write.precondition, write.removal, write.working
			}
			if HasTableAnchorMutation(retry.ops) {
				_, checkErr := runBatch(newBatchTree(retry.batch.beforeTree), retry.ops, func(current *batchTree, operation model.EditOp) error {
					if precondition == nil {
						return s.validateTableEditAnchors(ctx, artifactID, current, operation)
					}
					_, _, checkErr := s.prevalidateTableEditAnchor(ctx, artifactID, current, operation)
					return checkErr
				}, nil, working)
				if checkErr != nil {
					return checkErr
				}
			}
			if precondition != nil {
				if checkErr := checkEditPrecondition(cmp.Or(write.asRead, before), *precondition); checkErr != nil {
					return checkErr
				}
				start := newBatchTree(retry.batch.beforeTree)
				start.asRead = write.asRead
				if _, checkErr := requirePreconditionCoverage(start, retry.ops, *precondition, working); checkErr != nil {
					return checkErr
				}
			}
			if removal == model.RemovalNeedsToken {
				held := retry.batch.beforeTree
				if _, checkErr := runBatch(newBatchTree(held), retry.ops, refuseUnquotedRemoval(held), nil, working); checkErr != nil {
					return checkErr
				}
			}
			if dropped := droppedAskBlocks(retry.batch.beforeTree, retry.batch.tree); len(dropped) > 0 {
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
			judge := batchWrite{ops: retry.ops, batch: retry.batch, valid: retry.valid}
			if _, checkErr := s.refuseWrittenTree(ctx, tx, artifactID, growth{
				before: beforeMarkdown, after: markdown, unchanged: beforeMarkdown == markdown,
				anchors:     anchorWatch{before: prior},
				serverState: func() bool { return prior != nil && retry.valid.Node().EqualOutsideServerState(prior) },
			}, nil, renderedTree{tree: retry.valid.Node(), markdown: markdown, offsets: offsets}, &judge); checkErr != nil {
				return checkErr
			}
			return unwritable(retry.valid, retry.batch.beforeTree)
		}
		if checkErr := qualify(); checkErr != nil {
			var invalidAsk *ErrInvalidAskBlock
			var invalidPrecondition *ErrInvalidPrecondition
			var failedPrecondition *ErrPreconditionFailed
			var answeredAsk *ErrAnsweredAskKept
			var indexOwed *BlockIndexOwedError
			if !isEditRefusal(checkErr) && !errors.Is(checkErr, pmdoc.ErrBlockPointer) && !errors.Is(checkErr, ErrDocSchema) &&
				!errors.As(checkErr, &invalidAsk) && !errors.As(checkErr, &invalidPrecondition) &&
				!errors.As(checkErr, &failedPrecondition) && !errors.As(checkErr, &answeredAsk) &&
				!errors.As(checkErr, &indexOwed) {
				return checkErr
			}
			*candidate.cause = checkErr
		}
	}
	return err
}

func (op *liveOperation) refuseUnwritable(valid pmdoc.ValidDocument, held *pmdoc.Node) error {
	if op.step != nil {
		return refuseUnwritableRetry(op.step.live, valid, held)
	}
	return refuseUnwritableRetry(op.fork, valid, held)
}

func refuseUnwritableRetry(document *crdt.Doc, valid pmdoc.ValidDocument, held *pmdoc.Node) error {
	if document == nil {
		return errors.New("a placement retry has no live document to write over")
	}
	fragment := document.GetXmlFragment(fragmentName)
	_, err := document.Speculate(crdt.NewClientID(), nil, func(transaction *crdt.Transaction) error {
		return pmdoc.UpdateDocument(transaction, fragment, valid, held)
	})
	return err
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

func writtenRendering(written *renderedTree, tree pmdoc.ValidDocument) (now renderedTree, err error) {
	now.tree = tree.Node()
	if written != nil && written.tree != nil {
		same := written.tree.EqualWithBlockIDs(now.tree)
		if same {
			now.runs, now.token = written.runs, written.token
		}
		if same || written.tree.RendersAs(now.tree) {
			now.markdown, now.offsets, now.layout = written.markdown, written.offsets, written.layout
			return now, nil
		}
	}
	now.markdown, now.offsets, now.layout, err = documentRenderingValidWithLayout(tree)
	if written != nil && now.markdown == written.markdown {
		now.layout = now.layout.WithReading(written.layout.Reading())
	}
	return now, err
}

func (s *Service) applyMargin(ctx context.Context, artifactID string, actor model.Actor, markID string, record MarkRecord) error {
	plain, err := toPlain(record)
	if err != nil {
		return err
	}
	op, err := s.openLiveOperation(ctx, artifactID, false)
	if err != nil {
		return err
	}
	defer op.abandon()
	again := false
	rendered, err := underDocumentSchema(ctx, artifactID, func() (*pmdoc.RenderedDocument, error) {
		if again {
			if err := s.reforkLiveOperation(ctx, &op); err != nil {
				return nil, err
			}
		}
		again = true
		return s.runMargin(&op, markID, plain)
	})
	if err != nil {
		return err
	}
	op.marksAlone = true
	return s.recordLiveOperation(ctx, &op, actor, rendered, false, publishedRendering{})
}

func (s *Service) runMargin(op *liveOperation, markID string, plain any) (*pmdoc.RenderedDocument, error) {
	_, reused := s.reuseRendering(op.write, op.fork, "margin")
	rendered := op.write.rendered
	var outsideSchema error
	if !reused {
		schema := pmdoc.ServedSchema()
		valid, readErr := s.readForkTree(op.fork)
		if readErr == nil {
			rendered, readErr = renderedDocumentOf(schema, valid)
		}
		if readErr != nil {
			if !errors.Is(readErr, ErrDocOutsideSchema) {
				return nil, readErr
			}
			outsideSchema = readErr
		}
	}
	margin, err := op.change(func() error {
		marks := op.fork.GetMap(marksMapName)
		op.fork.Transact(func(txn *crdt.Transaction) {
			marks.Set(txn, markID, plain)
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if outsideSchema != nil {
		return nil, outsideSchema
	}
	if err := margin.refusal(); err != nil {
		return nil, err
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

//carry:part block_pointer_checks.go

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

//carry:part whole_text_writes.go

//carry:part dropped_asks.go

//carry:part document_reads.go

//carry:part version_reads.go

//carry:part document_reads.go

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

//carry:part version_writes.go

//carry:part version_reads.go

//carry:part edit_batches.go

//carry:part version_captures.go

//carry:part document_reads.go

//carry:part edit_batches.go

//carry:part ask_block_in_step.go

//carry:part version_writes.go

func (s *Service) serviceTransact(transact func(func(*crdt.Transaction))) (wrapped func(func(*crdt.Transaction)), release func()) {
	var origin any
	wrapped = func(inner func(*crdt.Transaction)) {
		transact(func(txn *crdt.Transaction) {
			if origin == nil {
				origin = txn.Origin
				s.serviceOrigins.Store(origin, struct{}{})
			}
			s.serviceSeams.runInServiceTransaction(txn)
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

//carry:part edit_batches.go

//carry:part version_captures.go

//carry:part dropped_asks.go

//carry:part version_captures.go

//carry:part document_reads.go

//carry:part version_reads.go

//carry:part version_writes.go

type renderedTree struct {
	tree     *pmdoc.Node
	token    string
	markdown string
	offsets  []pmdoc.BlockOffset
	layout   *pmdoc.Layout
	runs     []pmdoc.BlockRun
	head     *int64
	schema   pmdoc.Schema
	again    func() (renderedTree, error)

	otherTree    bool
	droppedLinks int
}

//carry:part version_writes.go

//carry:part version_reads.go

//carry:part version_authors.go

//carry:part edit_batches.go

//carry:part edit_previews.go
