package docs

import (
	"cmp"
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
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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
	places           settledPlaces
	removals         func(tree *pmdoc.Node) error
	index            indexPart
	keptEditor       *model.Actor
	staged           *stagedVersion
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
	tx             pgx.Tx
	write          *liveWrite
	fork           *crdt.Doc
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

func (s *Service) treeAfterWrite(op *liveOperation, edited *pmdoc.ValidDocument, updates int) (pmdoc.ValidDocument, error) {
	if edited != nil && edited.Node() != nil && updates == 1 {
		return *edited, nil
	}
	return s.readForkTree(op.fork)
}

func (s *Service) recordLiveOperation(ctx context.Context, op *liveOperation, actor model.Actor, rendered *pmdoc.RenderedDocument, contentChanged bool, rendering publishedRendering) error {
	var update []byte
	var version persistence.Version
	if op.write.cold && !op.write.rebuilt && needsDecodeCapCheck(op.fork) {
		fork, err := s.rebuildFork(ctx, op.write, op.updates)
		if err != nil {
			return err
		}
		op.fork = fork
	}
	if refusal := refuseUndecodable(op.fork); refusal != nil {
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
	if err := s.refreshAnchorsOf(ctx, op.tx, op.write.artifactID, rendered.Tree, actor, anchorRefreshing{
		decidedComment: op.decidedComment, settled: op.settled, quoteStays: op.settled != nil && !contentChanged,
	}); err != nil {
		return fmt.Errorf("refresh transactional document anchors: %w", err)
	}
	op.write.anchorsTree = rendered.Tree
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

type liveWriteOptions struct {
	rendered       *renderedTree
	stamp          *RenderStamp
	capRebuild     capRebuildKind
	readSaved      func(*crdt.Snapshot, pmdoc.ValidDocument, bool) error
	refuse         *batchWrite
	decidedComment string
	asRead         **pmdoc.Node
	edited         *pmdoc.ValidDocument
	marksAlone     *bool
}

func (s *Service) applyLiveOperation(ctx context.Context, artifactID string, actor model.Actor, opts liveWriteOptions, mutate liveMutation) error {
	op, err := s.openLiveOperation(ctx, artifactID)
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
		return s.runLiveOperation(ctx, &op, actor, opts, mutate)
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
	if err := s.recordLiveOperation(ctx, &op, actor, made.rendered, contentChanged, made.rendering); err != nil {
		return err
	}
	s.logDroppedImageLinks(artifactID, made.droppedLinks)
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

func (s *Service) reforkLiveOperation(ctx context.Context, op *liveOperation) error {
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
	if opts.edited != nil {
		*opts.edited = pmdoc.ValidDocument{}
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
	var readTree *pmdoc.Node
	var places *settledPlaces
	// An unchanged write drops the fork, and the places put on it with it, so what it answers as
	// saved is the document as it was before them.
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
	margin, mutateErr := op.change(func() error {
		return mutate(fork, before, started, func(inner func(*crdt.Transaction)) { fork.Transact(inner) })
	})
	if mutateErr != nil {
		return writtenOperation{}, joinedSchemaError(s.qualifyPlacementRetries(ctx, op.tx, write.artifactID, before.Node(), opts.refuse, actor, func() (string, error) {
			was, err := started()
			if err != nil {
				return "", err
			}
			return was.Markdown, nil
		}, func() (*crdt.Doc, error) { return fork, nil }, mutateErr), start)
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
	tree, err := s.treeAfterWrite(op, opts.edited, len(op.updates)-placed)
	var markdown string
	var offsets []pmdoc.BlockOffset
	var layout *pmdoc.Layout
	if err == nil {
		markdown, offsets, layout, err = writtenRendering(opts.rendered, tree)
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
	unchanged := beforeMarkdown == markdown
	if unchanged {
		markdown = beforeMarkdown
		if err == nil && opts.marksAlone != nil && *opts.marksAlone {
			layout = layout.WithReading(was.Layout.Reading())
		}
	}
	if err == nil {
		contentChanged, weighedFrom = !unchanged, before.Node()
	}
	var added map[string]struct{}
	if contentChanged {
		added = addedAskBlockIDs(before.Node(), tree.Node())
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
	written := renderedTree{tree: tree.Node(), markdown: markdown, offsets: offsets, layout: layout}
	if opts.rendered != nil && layout != nil && layout == opts.rendered.layout {
		written.runs, written.token = opts.rendered.runs, opts.rendered.token
	}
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
	made := writtenOperation{rendered: &pmdoc.RenderedDocument{Tree: written.tree, Token: written.token, Markdown: written.markdown, Offsets: written.offsets, Layout: written.layout, Schema: schema}, droppedLinks: written.droppedLinks, contentChanged: contentChanged, added: added, excused: excused, readTree: readTree, places: places}
	if op.read.warm() {
		made.rendering = publishedRendering{forkReadMark: op.read, tree: written.tree, rendered: layoutRenderingWith(schema, written.markdown, written.offsets, written.layout), forkVector: fork.StateVector()}
	}
	return made, nil
}

type writtenOperation struct {
	rendered       *pmdoc.RenderedDocument
	droppedLinks   int
	contentChanged bool
	unchanged      bool
	added          map[string]struct{}
	excused        []pmdoc.StoredMisread
	rendering      publishedRendering
	readTree       *pmdoc.Node
	places         *settledPlaces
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
	if err := refuseCICheckBlocks(ctx, tx, artifactID, introduced); err != nil {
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
	markdown, offsets, layout, err := documentRenderingValidWithLayout(tree)
	if written != nil && markdown == written.markdown {
		layout = layout.WithReading(written.layout.Reading())
	}
	return markdown, offsets, layout, err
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

type pointerCallerKey struct{}

type pointerCaller struct {
	actor  model.Actor
	reader func(context.Context) (model.Actor, error)
}

// Resolve the viewer only when an owed index could admit the pointer so malformed requests fail first.
func WithPointerCaller(ctx context.Context, caller model.Actor, reader func(context.Context) (model.Actor, error)) context.Context {
	return context.WithValue(ctx, pointerCallerKey{}, pointerCaller{actor: caller, reader: reader})
}

// BlockIndexOwedError refuses a new pointer that the block index does not admit, at a block of a
// document whose newest version is not indexed. That version can hold the block, or hold it with
// another type, so the same write can land later.
type BlockIndexOwedError struct {
	Document, Block string
	Version         int
}

func (e *BlockIndexOwedError) Error() string {
	return fmt.Sprintf("the server cannot check %s: version %d of %s is not in the block index", e.Block, e.Version, e.Document)
}

// refuseBlockPointers refuses each pointer that no index can make valid. owed is a pointer that an owed index can
// still make valid.
func refuseBlockPointers(ctx context.Context, tx pgx.Tx, artifactID string, tree, prior *pmdoc.Node, offsets []pmdoc.BlockOffset) (owed *BlockIndexOwedError, err error) {
	refused := pmdoc.CheckBlockPointers(tree, prior, func(pointers []pmdoc.BlockPointer) (pmdoc.BlockWriting, map[string]pmdoc.BlockTarget, error) {
		address, err := addressOfDocument(ctx, tx, artifactID)
		if err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
		caller, _ := ctx.Value(pointerCallerKey{}).(pointerCaller)
		writing, found, err := refs.BlockTargets(ctx, tx, artifactID, address, offsets, pointers, caller.actor)
		if err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
		indexed, err := markOwedTargets(ctx, tx, writing.Document, pointers, found, caller.reader)
		if err != nil || !indexed {
			return writing, found, err
		}
		// The pass can index a document between the read of its types and that of what it owes.
		_, again, err := refs.BlockTargets(ctx, tx, artifactID, address, offsets, pointers, caller.actor)
		if err != nil {
			return pmdoc.BlockWriting{}, nil, err
		}
		for nodeID, target := range found {
			if target.Unsettled != nil {
				again[nodeID] = target
			}
		}
		return writing, again, nil
	})
	if refused != nil && !errors.As(refused, &owed) {
		return nil, refused
	}
	if err := pmdoc.CheckRequirementNodes(tree, prior, func(ids []string) (string, map[string]bool, error) {
		address, err := addressOfDocument(ctx, tx, artifactID)
		if err != nil || address.IssueKey == "" {
			return "", nil, err
		}
		ancestors, err := refs.WritingAncestors(ctx, tx, address)
		if err != nil {
			return "", nil, err
		}
		caller, _ := ctx.Value(pointerCallerKey{}).(pointerCaller)
		readable, err := refs.ReadableIssues(ctx, tx, caller.actor, ancestors)
		if err != nil {
			return "", nil, err
		}
		held, err := graphstore.RequirementsOfIssues(ctx, tx, append([]string{address.IssueKey}, readable...), ids)
		return address.IssueKey, held, err
	}); err != nil {
		return nil, err
	}
	if err := pmdoc.CheckIssueTies(tree, prior, func() (string, error) {
		address, err := addressOfDocument(ctx, tx, artifactID)
		if err != nil {
			return "", err
		}
		return address.IssueKey, nil
	}); err != nil {
		return nil, err
	}
	return owed, nil
}

// markOwedTargets marks each target that found does not admit and that an owed index can still give
// its type. indexed says that such a target stands in a document that owes no index.
func markOwedTargets(ctx context.Context, tx pgx.Tx, written string, pointers []pmdoc.BlockPointer, found map[string]pmdoc.BlockTarget, readerOf func(context.Context) (model.Actor, error)) (indexed bool, err error) {
	if readerOf == nil {
		// A write that the server makes for itself carries no caller, and nobody sends it again.
		return false, nil
	}
	documents := map[string]refs.OwedBlock{}
	for _, pointer := range pointers {
		nodeID := text.TargetID(pointer.Target)
		target, stands := found[nodeID]
		// The written document's blocks are the write's own, so a type found there is final.
		if !stands || target.Document == written || pointer.Admits(target) {
			continue
		}
		owed, asked := documents[target.Document]
		if !asked {
			reader, err := readerOf(ctx)
			if err != nil {
				return false, err
			}
			var owes bool
			if owed, owes, err = refs.OwedBlockNode(ctx, tx, reader, nodeID); err != nil {
				return false, err
			}
			documents[target.Document] = owed
			indexed = indexed || !owes
		}
		// A document that the caller may not see answers as one that does not exist. A retired one
		// gets no index, so a retry would be refused for ever.
		if owed.Seen && !owed.Retired {
			target.Unsettled = &BlockIndexOwedError{
				Document: owed.Node.Document, Block: refs.BlockRef(owed.Node.Document, pointer.Target.Block), Version: owed.Version,
			}
			found[nodeID] = target
		}
	}
	return indexed, nil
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
	parsed, read, err := pmdoc.ParseWrittenToCheck(markdown)
	checked, size, err := checkedInput(markdown, parsed, read, err)
	if err != nil {
		return "", err
	}
	seeded, err := seedOf(checked.tree, func() (renderedTree, error) { return fittedRendering(checked, size, notInTransaction) })
	return seeded.markdown, err
}

func seedRendering(markdown string, working stillWorking) (seeded renderedTree, read pmdoc.WrittenReadBack, err error) {
	tree, _, read, err := parseWrittenReplacing(nil, markdown)
	if err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, err
	}
	seeded, err = seedOf(tree, func() (renderedTree, error) { return wholeDocumentRendering(tree, working) })
	if err != nil {
		return renderedTree{}, pmdoc.WrittenReadBack{}, err
	}
	if seeded.droppedLinks > 0 {
		read = pmdoc.WrittenReadBack{}
	}
	read = seeded.readAs(read)
	return seeded, read, nil
}

func seedOf(tree *pmdoc.Node, rendered func() (renderedTree, error)) (renderedTree, error) {
	if err := validateWrittenAskBlocks(tree); err != nil {
		return renderedTree{}, &ErrInvalidAskBlock{Reason: err}
	}
	seeded, err := rendered()
	if err != nil {
		return renderedTree{}, err
	}
	checks := checkBlockNodes(seeded.tree)
	if err := refuseCICheckText(introducedCIChecks(checks, nil)); err != nil {
		return renderedTree{}, err
	}
	if err := refuseCheckBranches(checks, nil); err != nil {
		return renderedTree{}, err
	}
	return seeded, nil
}

func wholeDocumentRendering(tree *pmdoc.Node, working stillWorking) (whole renderedTree, err error) {
	if err := working(); err != nil {
		return renderedTree{}, err
	}
	whole.tree = tree
	if whole.markdown, whole.offsets, whole.layout, err = renderTreeWithLayout(tree); err != nil {
		return renderedTree{}, err
	}
	return fittedRendering(whole, renderingOf(whole.markdown), working)
}

func fittedRendering(whole renderedTree, size rendering, working stillWorking) (renderedTree, error) {
	err := weigh(renderingOf(""), size)
	if err != nil {
		_, whole, err = fitWithoutImageLinks(&renderingRefusal{err}, renderedTree{}, whole, working)
	}
	return whole, err
}

func ReplacementRendering(markdown string) (string, error) {
	parsed, read, err := pmdoc.ParseWrittenAsReplacement(markdown)
	checked, _, err := checkedInput(markdown, parsed, read, err)
	return checked.markdown, err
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
		if err := refuseWrittenBlocks(ctx, tx, artifactID, seeded.tree, nil, seeded.offsets); err != nil {
			return seedWrite{}, err
		}
		update, err := encodeDocumentTree(seeded.tree)
		if err != nil {
			return seedWrite{}, fmt.Errorf("seed live document tree: %w", err)
		}
		return seedWrite{
			rendered: seeded, read: read, update: update, askBlocks: askBlockIDs(seeded.tree),
			whole: wholeText{markdown: seeded.markdown, layout: seeded.layout, schemaVersion: pmdoc.DocumentSince(seeded.tree), stamp: renderStampOf(s.logger, artifactID, seeded, schema)},
		}, nil
	})
	if err != nil {
		return Stored{}, err
	}
	if _, err := s.persistence.AppendUpdateTx(ctx, tx, artifactID, made.update, true); err != nil {
		return Stored{}, fmt.Errorf("seed live document: %w", err)
	}
	seeded := made.rendered
	s.logDroppedImageLinks(artifactID, seeded.droppedLinks)
	ledgerFrom(ctx).seeded(artifactID, seeded, made.askBlocks, actor)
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
	var canonical string
	var read pmdoc.WrittenReadBack
	var unchanged bool
	var written renderedTree
	var orphans int
	var whole wholeText
	var roomRemovals map[string]map[string]heldRemoval
	err = s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{rendered: &written, stamp: &whole.stamp, capRebuild: capRebuildUpload}, func(doc *crdt.Doc, start pmdoc.ValidDocument, _ func() (*pmdoc.RenderedDocument, error), transact func(func(*crdt.Transaction))) error {
		unchanged, roomRemovals, orphans = false, nil, 0
		fragment := doc.GetXmlFragment(fragmentName)
		valid, err := startTree(start, doc)
		current := valid.Node()
		var currentMarkdown string
		if err == nil {
			currentMarkdown, err = documentMarkdownValid(valid)
		}
		repairing := errors.Is(err, ErrDocOutsideSchema)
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
			if err := checkEditPrecondition(current, *precondition); err != nil {
				return err
			}
		}
		working := s.stillWorkingIn(ctx)
		if err := working(); err != nil {
			return err
		}
		upload, err := readUpload(pmdoc.ParseWritten, current, markdown)
		if err != nil {
			return err
		}
		if err := working(); err != nil {
			return err
		}
		if upload, err = upload.withoutImageLinksWhereTooLarge(markdown, currentMarkdown, working); err != nil {
			return err
		}
		current, written, read = upload.live, upload.stored, upload.read
		target := written.tree
		canonical = written.markdown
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
			authors, err := s.pendingRoomAuthors(ctx, tx, artifactID, joinedLiveWrite(ctx, artifactID))
			if err == nil {
				roomRemovals, err = ledgerFrom(ctx).captureRemovals(func() error {
					return holdRoomRemovals(ctx, tx, artifactID, current, authors)
				})
			}
			if err != nil {
				return err
			}
		}
		whole = wholeText{markdown: canonical, schemaVersion: pmdoc.DocumentSince(target), repaired: repairing}
		if !repairing && currentMarkdown == canonical {
			unchanged = true
			return nil
		}
		whole.layout = written.layout
		type reanchor struct {
			mark  anchoredMark
			place pmdoc.Range
			attrs pmdoc.MarkAttrs
		}
		reanchors := make([]reanchor, 0, len(anchors))
		var decided map[anchorRowKey]markRecord
		if !repairing && len(anchors) > 0 {
			stands, err := upload.stands.In(current, target)
			if err != nil {
				return err
			}
			placing := uploadAnchors{
				live: current, target: target, stands: stands, aligned: upload.stands,
				liveQuotes: valid.QuoteFinder(), uploaded: pmdoc.NewQuoteFinder(target),
			}
			chosen, err := placing.choose(anchors)
			if err != nil {
				return err
			}
			var places map[pmdoc.MarkRef][]pmdoc.Range
			if places, decided, orphans, err = placing.decide(anchors, chosen); err != nil {
				return err
			}
			for _, mark := range anchors {
				ref := mark.markRef()
				for _, place := range places[ref] {
					reanchors = append(reanchors, reanchor{mark: mark, place: place, attrs: chosen[ref].attrs})
				}
				delete(places, ref)
			}
			if err := working(); err != nil {
				return err
			}
		}
		write := target
		if len(reanchors) > 0 {
			if write, err = markedOnScratch(target, func(txn *crdt.Transaction, writer *pmdoc.MarkWriter) error {
				for _, reanchor := range reanchors {
					mark := pmdoc.Mark{Type: reanchor.mark.markType, Attrs: reanchor.attrs}
					refused := writer.Mark(txn, reanchor.place, mark)
					if refused == nil || errors.Is(refused, pmdoc.ErrTargetNotFound) {
						continue
					}
					return reanchorError(reanchor.mark, refused)
				}
				return nil
			}); err != nil {
				return err
			}
		}
		if held := joinedLiveWrite(ctx, artifactID); held != nil {
			ledgerFrom(ctx).stageUploadVerdicts(held, anchors, decided)
		}
		if err := working(); err != nil {
			return err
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
	ledger := ledgerFrom(ctx)
	ledger.uploaded(artifactID, orphans)
	ledger.stageRemovals(roomRemovals)
	ledger.wroteReadBack(artifactID, read)
	if err := ledger.wroteWholeText(ctx, tx, artifactID, whole, written.tree); err != nil {
		return Stored{}, err
	}
	return Stored{Markdown: canonical, Tree: written.tree}, nil
}

func markedOnScratch(target *pmdoc.Node, mark func(txn *crdt.Transaction, writer *pmdoc.MarkWriter) error) (*pmdoc.Node, error) {
	scratch := newDocumentCopy()
	fragment := scratch.GetXmlFragment(fragmentName)
	var marked *pmdoc.Node
	err := scratch.TransactE(func(txn *crdt.Transaction) error {
		if err := writeJudged(txn, fragment, target); err != nil {
			return err
		}
		if err := mark(txn, pmdoc.NewMarkWriter(fragment)); err != nil {
			return err
		}
		var err error
		marked, err = pmdoc.ReadInTransaction(txn, fragment)
		return err
	})
	return marked, err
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

func refuseDroppedAnsweredAsks(ctx context.Context, q store.Queryer, artifactID string, after *pmdoc.Node, lost func(blockID string) bool, standing bool) error {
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
	text, err := s.renderedRead(ctx, artifactID, readCommitted, func(tree *pmdoc.Node) (renderedDocument, error) {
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
		s.serviceSeams.runAfterDocumentRead(artifactID)
		switch {
		case read != nil:
			return &renderedDocument{markdown: read.markdown, token: read.token, blocks: read.blocks, unnamed: read.unnamed, loaded: read.stamp}, nil
		case tree == nil:
			return nil, nil
		}
		text, err := render(tree)
		if err != nil {
			return nil, err
		}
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
		tree, err := s.readForkTree(fork)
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
	tree, held, err := s.heldTree(ctx, artifactID)
	if err != nil || held {
		return tree, nil, err
	}
	var loaded guardedLoadResult
	err = whileLoading(ctx, func() (err error) {
		loaded, err = loadRoomHistory(ctx, s.persistence, artifactID)
		return err
	})
	if err != nil {
		if store.ClientLeft(ctx, err) {
			return nil, nil, clientEndedLoad(ctx, err)
		}
		if !blamesDocument(err) {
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
	if err := joinGuardedPart(doc, loaded.guarded); err != nil {
		return nil, nil, err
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
	text, err := s.renderedRead(ctx, artifactID, readRendered, renderDocumentTree)
	if text == nil {
		return "", nil, err
	}
	return text.markdown, slices.Clone(text.blocks), nil
}

func (s *Service) indexedRead(ctx context.Context, artifactID string) (markdown string, blocks []pmdoc.BlockOffset, hasState bool, err error) {
	rendered, hasState, err := s.indexedDocument(ctx, artifactID)
	return rendered.markdown, rendered.offsets, hasState, err
}

func (s *Service) indexedDocument(ctx context.Context, artifactID string) (rendered renderedDocument, hasState bool, err error) {
	text, err := s.renderedRead(ctx, artifactID, readRendered, renderDocumentTree)
	if text == nil {
		return renderedDocument{}, false, err
	}
	text.offsets = artifactBlockOffsets(text.blocks)
	return *text, true, nil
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
	if err != nil {
		return nil, StoredVersionError(err)
	}
	return tree, nil
}

// StoredVersionError is why a stored version does not read back. Where a newer build wrote the version, that is
// ErrDocNewerContent.
func StoredVersionError(err error) error {
	if errors.Is(err, pmdoc.ErrUnknownElement) {
		return newerContent(err)
	}
	return err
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
	markdown string
	offsets  []pmdoc.BlockOffset
	blocks   []model.ArtifactBlock
	unnamed  bool
	token    string
	tokenErr error
	loaded   DocumentStamp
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
	return renderedDocument{markdown: markdown, offsets: offsets, blocks: blocks, unnamed: pmdoc.BlockIDRepairCount(tree.Node()) > 0,
		token: tokens.document, tokenErr: tokens.documentErr}, nil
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
	return s.snapshotVersion(ctx, artifactID, actor, false)
}

func (s *Service) SettleVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error) {
	return s.snapshotVersion(ctx, artifactID, actor, true)
}

func (s *Service) snapshotVersion(ctx context.Context, artifactID string, actor model.Actor, settles bool) (VersionResult, error) {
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
	unwritten := func() (VersionResult, error) {
		if err := refreshUnstoredAnchors(ctx, artifactID, rendered.tree); err != nil {
			return VersionResult{}, err
		}
		return VersionResult{Version: latest.Version}, nil
	}
	if latest.holds(rendered.markdown) {
		return unwritten()
	}
	if !pmdoc.OtherRenderer(latest.rendererVersion) {
		changed, err := contentChangedSinceVersion(ctx, tx, artifactID, latest.docUpdateVersion)
		if err != nil {
			return VersionResult{}, err
		}
		if !changed && readsAs(latest.markdown, latest.schemaVersion, rendered.markdown) {
			return unwritten()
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
		closedIssue:      closedIssue,
		settlement:       settles,
		index:            indexUnlessMuchChanged,
		removals: func(tree *pmdoc.Node) error {
			return holdRoomRemovals(ctx, tx, artifactID, roomReadTree(ctx, artifactID, tree), capture.roomAuthors())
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

func (s *Service) prevalidateLiveOperations(ctx context.Context, tx pgx.Tx, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition, actor model.Actor, working stillWorking) (*prevalidatedBatch, error) {
	read, rendered, err := s.prevalidationTree(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	tree, err := s.withPlacesDecided(ctx, tx, artifactID, read)
	if err != nil {
		return nil, err
	}
	start := newBatchTree(tree)
	start.rendered = rendered
	prevalidated, err := s.prevalidateOperations(ctx, artifactID, start, ops, *precondition, working)
	if err != nil {
		return nil, s.qualifyPlacementRetries(ctx, tx, artifactID, tree, &batchWrite{ops: ops, precondition: precondition, working: working, asRead: read}, actor, func() (string, error) {
			return documentMarkdown(tree)
		}, func() (*crdt.Doc, error) { return s.joinRead(ctx, artifactID) }, err)
	}
	return prevalidated, nil
}

func (s *Service) prevalidationTree(ctx context.Context, artifactID string) (*pmdoc.Node, *pmdoc.RenderedDocument, error) {
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil || len(write.updates) > 0 {
		tree, err := s.docTree(ctx, artifactID)
		return tree, nil, err
	}
	fork, err := s.forkLive(ctx, write)
	if err != nil {
		return nil, nil, err
	}
	if write.prepared.tree.Node() == nil {
		read, err := s.readMarkedTree(fork)
		if err != nil {
			return nil, nil, err
		}
		write.prepared = read
	}
	tree := write.prepared.tree.Node()
	return tree, write.renderingOf(tree), nil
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
	working := s.stillWorkingIn(ctx)
	if !precondition.ChecksContent() {
		return s.applyOpsUnconditional(ctx, artifactID, ops, actor, working)
	}
	if _, err := s.joinLiveWrite(ctx, ledgerFrom(ctx), artifactID); err != nil {
		return EditOutcome{}, err
	}
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		return EditOutcome{}, err
	}
	if len(ops) == 0 {
		tree, err := s.docTree(ctx, artifactID)
		if err != nil {
			return EditOutcome{}, err
		}
		token, err := checkedToken(tree, *precondition)
		if err != nil {
			return EditOutcome{}, err
		}
		return EditOutcome{Token: token}, nil
	}
	write := batchWrite{ops: ops, precondition: precondition, working: working}
	if HasTableAnchorMutation(ops) {
		prevalidated, err := s.prevalidateLiveOperations(ctx, tx, artifactID, ops, precondition, actor, s.stillWorkingIn(ctx))
		if err != nil {
			return EditOutcome{}, fmt.Errorf("prevalidate live document operations: %w", err)
		}
		if err := checkTableAnchorRows(ctx, tx, artifactID, prevalidated.snapshots); err != nil {
			return EditOutcome{}, err
		}
		write.prevalidated = prevalidated
		s.releasePassedFork(ctx, joinedLiveWrite(ctx, artifactID))
	}
	err := s.applyLiveOperation(ctx, artifactID, actor, write.options(), func(doc *crdt.Doc, current pmdoc.ValidDocument, previous func() (*pmdoc.RenderedDocument, error), transact func(func(*crdt.Transaction))) error {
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
			start.asRead, start.rendered = write.asRead, joinedLiveWrite(ctx, artifactID).rendered
			read := cmp.Or(write.asRead, tree)
			if err := checkEditPrecondition(read, *precondition); err != nil {
				mutationErr = adviseRemovedPreconditionBlock(start, ops, err)
				return
			}
			if mutationErr = checkReviewedDocument(ctx, read, precondition.Document); mutationErr != nil {
				return
			}
			stamped := stampAskBlockIDs(tree)
			var unguarded []model.EditBlockPrecondition
			if write.batch, unguarded, err = write.run(start); err != nil {
				mutationErr = err
				return
			}
			if write.outcome, write.valid, write.written, mutationErr = s.finishBatch(ctx, artifactID, write.batch, len(ops), dropperOf(ctx, actor), previous, working); mutationErr != nil {
				return
			}
			write.outcome.UnguardedBlocks = unguarded
			mutationErr = recordInsertedText(ctx, artifactID, "", false, fragment, since, write.batch.writes, func() error {
				if err := working(); err != nil {
					return err
				}
				var err error
				if write.edited, err = pmdoc.UpdateEditedDocument(transaction, fragment, current, write.written.runs, write.valid, tree); err != nil {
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
	return write.answer(ctx, err)
}

type batchWrite struct {
	ops          []model.EditOp
	batch        editBatch
	valid        pmdoc.ValidDocument
	written      renderedTree
	outcome      EditOutcome
	reading      pmdoc.TextReading
	precondition *model.EditPrecondition
	prevalidated *prevalidatedBatch
	working      stillWorking
	asRead       *pmdoc.Node
	edited       pmdoc.ValidDocument
}

func (w *batchWrite) run(start *batchTree) (editBatch, []model.EditBlockPrecondition, error) {
	var snapshots []tableAnchorSnapshot
	if first := w.prevalidated; first != nil {
		if first.serves(start.node) {
			unguarded, err := first.coverage.unguarded(start)
			return first.batch, unguarded, err
		}
		snapshots = first.snapshots
	}
	return applyGuardedBatch(start, w.ops, *w.precondition, checkTableSnapshots(snapshots), w.working)
}

func (w *batchWrite) options() liveWriteOptions {
	return liveWriteOptions{rendered: &w.written, refuse: w, capRebuild: capRebuildEdit, asRead: &w.asRead, edited: &w.edited}
}

func (w *batchWrite) measure(written renderedTree) pmdoc.DocumentSize {
	if w.reading.Known() {
		return w.reading.Size(written.markdown)
	}
	if w.batch.kept == nil {
		w.batch.kept = &pmdoc.WrittenReadBack{}
	}
	return pmdoc.MeasureRendering(written.tree, written.markdown, w.batch.kept)
}

func (w *batchWrite) readChanges(before *pmdoc.RenderedDocument, written renderedTree) pmdoc.TextReading {
	if before == nil || written.runs == nil {
		return pmdoc.TextReading{}
	}
	after := &pmdoc.RenderedDocument{Tree: written.tree, Markdown: written.markdown, Offsets: written.offsets, Layout: written.layout}
	return before.ReadChanges(after, written.runs, w.batch.kept)
}

func (w *batchWrite) judgeStored(beforeValid bool, previous string, written renderedTree) ([]pmdoc.StoredMisread, error) {
	if w.reading.Known() {
		return nil, nil
	}
	var before *pmdoc.Node
	if beforeValid {
		before = w.batch.beforeTree
		if w.written.droppedLinks > 0 {
			before, _ = pmdoc.WithoutImageLinks(before)
		}
	}
	verdict, err := pmdoc.RefuseMisreadStored(before, previous, written.tree, written.markdown, w.batch.kept)
	if err != nil {
		return nil, err
	}
	if verdict.Refusal != nil {
		return nil, w.batch.storedRefusal(w.ops, w.valid, verdict)
	}
	w.reading = verdict.Reading
	return verdict.Excused, nil
}

func (w *batchWrite) answerWithoutImageLinks() error {
	w.batch.tree = w.written.tree
	stored, _, err := w.batch.outcome(w.outcome.Applied)
	if err != nil {
		return err
	}
	stored.UnguardedBlocks = w.outcome.UnguardedBlocks
	stored.Written = w.batch.readBack(w.written.tree, w.written.markdown, w.written.offsets)
	w.outcome = stored
	return nil
}

func (s *Service) finishBatch(ctx context.Context, artifactID string, batch editBatch, ops int, by dropper, previous func() (*pmdoc.RenderedDocument, error), working stillWorking) (EditOutcome, pmdoc.ValidDocument, renderedTree, error) {
	err := working()
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
	}
	batch, err = settleBatchTree(batch)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
	}
	next := batch.tree
	if write := joinedLiveWrite(ctx, artifactID); write != nil {
		ledgerFrom(ctx).stageRemovedMarks(write, batch.removedMarks)
	}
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
	if err := working(); err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
	}
	before, err := previous()
	if err != nil {
		before = nil
	}
	rendered, runs, err := renderedAfter(before, pmdoc.ServedSchema(), written)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
	}
	outcome.Written = batch.readBack(rendered.Tree, rendered.Markdown, rendered.Offsets)
	return outcome, written, renderedTree{tree: rendered.Tree, markdown: rendered.Markdown, offsets: rendered.Offsets, layout: rendered.Layout, runs: runs, token: outcome.Token}, nil
}

func renderedAfter(before *pmdoc.RenderedDocument, schema pmdoc.Schema, tree pmdoc.ValidDocument) (*pmdoc.RenderedDocument, []pmdoc.BlockRun, error) {
	var runs []pmdoc.BlockRun
	if before != nil {
		runs = before.RunsTo(tree.Node())
		if rendered := splicedRendering(before, runs, tree.Node()); rendered != nil {
			return rendered, runs, nil
		}
	}
	rendered, err := renderedDocumentOf(schema, tree)
	return rendered, runs, err
}

func splicedRendering(before *pmdoc.RenderedDocument, runs []pmdoc.BlockRun, after *pmdoc.Node) *pmdoc.RenderedDocument {
	blocksOf := func(tree *pmdoc.Node) func(int) (*pmdoc.Node, error) {
		return func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil }
	}
	markdown, offsets, layout, spliced := before.Layout.Splice(before.Markdown, before.Offsets, runs, blocksOf(after), blocksOf(before.Tree))
	if !spliced || before.Schema != pmdoc.ServedSchema() {
		return nil
	}
	return &pmdoc.RenderedDocument{Tree: after, Markdown: markdown, Offsets: offsets, Layout: layout, Schema: before.Schema}
}

func (w *batchWrite) answer(ctx context.Context, err error) (EditOutcome, error) {
	if errors.Is(err, websocket.ErrNoChanges) {
		return w.outcome, nil
	}
	if err != nil {
		err = invalidBlockPointerOp(err)
		if isEditRefusal(err) {
			return EditOutcome{}, err
		}
		return EditOutcome{}, fmt.Errorf("apply live document operations: %w", err)
	}
	if w.outcome.Changed {
		accesslog.EditOf(ctx).WroteDocument(len(w.written.markdown))
	}
	return w.outcome, nil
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
	err := s.applyLiveOperation(ctx, artifactID, actor, write.options(), func(doc *crdt.Doc, current pmdoc.ValidDocument, previous func() (*pmdoc.RenderedDocument, error), transact func(func(*crdt.Transaction))) error {
		fragment := doc.GetXmlFragment(fragmentName)
		since := authoredClock(ctx, artifactID, doc)
		start, err := editTree(current, func() (*pmdoc.Node, error) { return treeOf(doc) })
		if err != nil {
			return err
		}
		tree := start.node
		start.rendered = joinedLiveWrite(ctx, artifactID).rendered
		stamped := stampAskBlockIDs(tree)
		if write.batch, err = s.applyOperations(ctx, artifactID, start, ops, working); err != nil {
			return err
		}
		if write.outcome, write.valid, write.written, err = s.finishBatch(ctx, artifactID, write.batch, len(ops), dropperOf(ctx, actor), previous, working); err != nil {
			return err
		}
		return recordInsertedText(ctx, artifactID, "", false, fragment, since, write.batch.writes, func() error {
			if err := working(); err != nil {
				return err
			}
			var updateErr error
			transact(func(transaction *crdt.Transaction) {
				if write.edited, updateErr = pmdoc.UpdateEditedDocument(transaction, fragment, current, write.written.runs, write.valid, tree); updateErr != nil {
					return
				}
				s.registerStampedAskBlocks(ctx, artifactID, stamped)
			})
			return updateErr
		})
	})
	return write.answer(ctx, err)
}

func startTree(current pmdoc.ValidDocument, doc *crdt.Doc) (pmdoc.ValidDocument, error) {
	if current.Node() != nil {
		return current, nil
	}
	return treeOfUnshared(doc)
}

func editTree(current pmdoc.ValidDocument, read func() (*pmdoc.Node, error)) (*batchTree, error) {
	if current.Node() != nil && pmdoc.BlockIDRepairCount(current.Node()) == 0 {
		start := validatedBatchTree(current)
		start.distinctIDs = true
		return start, nil
	}
	tree, err := read()
	if err != nil {
		return nil, err
	}
	return newBatchTree(tree), nil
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
		index:            indexUnlessMuchChanged,
		removals: func(tree *pmdoc.Node) error {
			return holdRoomRemovals(ctx, tx, artifactID, roomReadTree(ctx, artifactID, tree), capture.roomAuthors())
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
	s.serviceSeams.runAfterReadWarm(room)
	history, deletes, err := historyHeadUnderDocumentLock(ctx, tx, room)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	state := s.lockState(room)
	through := state.creditSeq.Load()
	s.unlockState(room, state)
	s.serviceSeams.runAfterCaptureAuthorsTake(room)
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
		if err := s.storeRoomAhead(ctx, tx, room, state, point, "a version"); err != nil {
			return renderedTree{}, authorCapture{}, err
		}
	}
	render := func() (renderedTree, error) {
		if fromStore {
			return renderStorable(ctx, tx, room, func() (*pmdoc.Node, error) { return s.storedTree(ctx, room) })
		}
		return renderStorable(ctx, tx, room, func() (*pmdoc.Node, error) { return stateTree(read) })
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

func renderStorable(ctx context.Context, tx pgx.Tx, artifactID string, read func() (*pmdoc.Node, error)) (renderedTree, error) {
	schema := pmdoc.ServedSchema()
	tree, err := read()
	if err != nil {
		return renderedTree{}, err
	}
	storable, err := storableVersionTree(ctx, tx, artifactID, tree)
	if err != nil {
		return renderedTree{}, err
	}
	markdown, offsets, err := documentMarkdownWithOffsets(storable)
	if err != nil {
		return renderedTree{}, err
	}
	return renderedTree{tree: storable, markdown: markdown, offsets: offsets, schema: schema, otherTree: storable != tree}, nil
}

func storableVersionTree(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node) (*pmdoc.Node, error) {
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

func (s *Service) refuseFailedRoom(room string, state *roomState) error {
	err := state.failure()
	if err != nil {
		s.log().Warn("dispatch: refuse a joined write on a failed document room", "room", room, "error", LoggedError(err))
	}
	return err
}

func (s *Service) storeRoomAhead(ctx context.Context, tx pgx.Tx, room string, state *roomState, point roomPoint, ahead string) error {
	if err := ledgerFrom(ctx).flushThrough(ctx, tx, room, point); err != nil {
		return fmt.Errorf("store the room's updates ahead of %s: %w", ahead, err)
	}
	return s.refuseFailedRoom(room, state)
}

func (s *Service) captureWrite(ctx context.Context, tx pgx.Tx, room string, write *liveWrite, actor *model.Actor) (renderedTree, authorCapture, error) {
	fork, err := s.forkLive(ctx, write)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := s.storeRoomAhead(ctx, tx, room, write.state, write.point, "a version"); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	bound := s.readCreditBound(ctx, room, write.forkSeq, write.point)
	capture, err := s.capturePendingAuthors(ctx, tx, room, write, actor, bound)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := s.refuseLostWrite(ctx, room, write, actor); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	s.serviceSeams.runAfterCaptureFork(room)
	if write.cold {
		capture = capture.withoutInflight(actor)
	}
	render := func() (renderedTree, error) {
		return renderStorable(ctx, tx, room, func() (*pmdoc.Node, error) {
			valid, err := s.readForkTree(fork)
			return valid.Node(), err
		})
	}
	rendered, reused := s.reuseRendering(write, fork, "capture")
	if reused {
		tree, err := storableVersionTree(ctx, tx, room, rendered.tree)
		if err != nil {
			return renderedTree{}, authorCapture{}, err
		}
		if tree != rendered.tree {
			markdown, offsets, err := documentMarkdownWithOffsets(tree)
			if err != nil {
				return renderedTree{}, authorCapture{}, err
			}
			rendered = renderedTree{tree: tree, markdown: markdown, offsets: offsets, schema: rendered.schema, otherTree: true}
		}
	} else if rendered, err = render(); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	rendered.again = render
	return rendered, capture, nil
}

func (s *Service) storedTree(ctx context.Context, artifactID string) (*pmdoc.Node, error) {
	return s.storedWithUpdates(ctx, artifactID, nil)
}

func (s *Service) loadStored(ctx context.Context, artifactID string) (loaded LoadedDocument, err error) {
	defer accesslog.EditOf(ctx).Load()()
	err = whileLoading(ctx, func() (err error) {
		loaded, err = s.persistence.LoadDocument(ctx, artifactID)
		return err
	})
	return loaded, err
}

func (s *Service) storedWithUpdates(ctx context.Context, artifactID string, unstored []byte) (*pmdoc.Node, error) {
	loaded, err := s.loadStored(ctx, artifactID)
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

func contentChangedSinceVersion(ctx context.Context, q store.Queryer, artifactID string, cursor int64) (bool, error) {
	var pending *pendingRoom
	if tx, inside := q.(pgx.Tx); inside {
		pending = pendingRoomOf(ctx, tx, artifactID)
	}
	var ceiling *int64
	if pending != nil {
		if pending.changed {
			return true, nil
		}
		ceiling = pending.recovered
	}
	var changed bool
	if err := q.QueryRow(ctx, `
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
	version    model.Version
	changes    model.ReferenceChanges
	blocks     graphstore.Uncaused
	leftBlocks bool // to the block-index pass
}

type stagedVersion struct {
	rendered renderedTree
	stamp    RenderStamp
	since    int
}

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
	runs, err := prepareVersionTaskRuns(ctx, tx, artifactID, planTaskIDs(tree))
	if err != nil {
		return versionWriteResult{}, err
	}
	part := spec.index
	if part == indexUnlessMuchChanged {
		// The insert of a version owes the index too, so what the document owed is read before it.
		ofEdit, err := s.indexPartOfEdit(ctx, tx, artifactID, rendered.offsets)
		if err != nil {
			return versionWriteResult{}, err
		}
		part = ofEdit
	}

	version, err := queueVersionInsert(ctx, tx, artifactID, markdown, spec.authors, spec.named, spec.summary, spec.docUpdateVersion, staged.stamp, staged.since, runs, rendered.layout)
	if err != nil {
		return versionWriteResult{}, err
	}
	if err := RecordTaskProgress(ctx, tx, artifactID, tree); err != nil {
		return versionWriteResult{}, err
	}
	index, err := s.indexDocument(ctx, tx, artifactID, version.Number, version.CreatedAt, markdown, rendered, spec.settled, part)
	if err != nil {
		return versionWriteResult{}, err
	}
	if !spec.closedIssue {
		if err := moveApprovalAsk(ctx, tx, s.events, artifactID, version, versions.Stored{Text: markdown}, tree, actor, spec.keptEditor, spec.settlement); err != nil {
			return versionWriteResult{}, err
		}
		if err := s.carryApproval(ctx, tx, artifactID, version, rendered, eventSink(ctx)); err != nil {
			return versionWriteResult{}, err
		}
	}
	if live := joinedLiveWrite(ctx, artifactID); live == nil || live.anchorsTree != tree {
		refreshing := anchorRefreshing{}
		if spec.settlement {
			refreshing.settled = &spec.places
		}
		if err := s.refreshAnchorsOf(ctx, tx, artifactID, tree, actor, refreshing); err != nil {
			return versionWriteResult{}, err
		}
	}
	if spec.capture != nil {
		if ledger := ledgerFrom(ctx); ledger != nil && ledger.tx == tx {
			ledger.recordVersion(artifactID, version, *spec.capture)
		}
	}
	return versionWriteResult{version: version, changes: index.changes, blocks: index.stated, leftBlocks: index.left}, nil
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
		if removals != nil {
			if err := removals(made.tree); err != nil {
				return stagedVersion{}, err
			}
		}
		return s.stampedVersion(artifactID, made), nil
	})
}

func (s *Service) stampedVersion(artifactID string, rendered renderedTree) stagedVersion {
	stamp := renderStampOf(s.logger, artifactID, rendered, rendered.schema)
	stamp.otherTree = rendered.otherTree
	return stagedVersion{rendered: rendered, stamp: stamp, since: pmdoc.DocumentSince(rendered.tree)}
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

const (
	insertReadingStatement = `
	insert into document_version_totals (artifact_id, doc_update_version, text_sha256, schema_digest, renderer_version, elements, nodes, cells, history_generation)
	values ($1, $2, $3, $4, $5, $6, $7, $8, `
	replaceReadingStatement = `)
	on conflict (artifact_id) do update set doc_update_version = excluded.doc_update_version, history_generation = excluded.history_generation,
		text_sha256 = excluded.text_sha256, schema_digest = excluded.schema_digest, renderer_version = excluded.renderer_version,
		elements = excluded.elements, nodes = excluded.nodes, cells = excluded.cells`
	storeReadingStatement     = insertReadingStatement + historyGenerationSQL + replaceReadingStatement
	storeLateReadingStatement = insertReadingStatement + `$9` + replaceReadingStatement + `
	where (document_version_totals.history_generation, document_version_totals.doc_update_version) < (excluded.history_generation, excluded.doc_update_version)`
)

const readingStandsStatement = `
	select exists (select from document_version_totals
		where artifact_id = $1 and (history_generation, doc_update_version) >= ($2, $3))`

const moveReadingStatement = `
	update document_version_totals set doc_update_version = $2
	where artifact_id = $1 and doc_update_version = $2 - 1`

func queueVersionInsert(ctx context.Context, tx pgx.Tx, artifactID, markdown string, authors []model.Actor, named bool, summary *string, docUpdateVersion *int64, stamp RenderStamp, schemaVersion int, runs versionTaskRuns, layout *pmdoc.Layout) (model.Version, error) {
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
	reading, known := layout.ReadingRecord(markdown)
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		if err := insert(b); err != nil || !known {
			return err
		}
		b.Queue("store the reading of a document version", storeReadingStatement, artifactID, cursor, reading.TextSHA256,
			reading.SchemaDigest, reading.RendererVersion, reading.Elements, reading.Nodes, reading.Cells)
		return nil
	}); err != nil {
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

func checkReviewedDocument(ctx context.Context, tree *pmdoc.Node, current string) error {
	expected := reviewedDocument(ctx)
	if expected == "" {
		return nil
	}
	if current == "" {
		var err error
		if current, err = nodeToken(tree); err != nil {
			return err
		}
	}
	if current != expected {
		return reviewedDocumentChanged(expected, current)
	}
	return nil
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
	token, err = checkedToken(tree, base)
	if err != nil {
		return "", "", "", err
	}
	batch, _, err := applyGuardedBatch(newBatchTree(tree), ops, base, nil, s.stillWorkingIn(ctx))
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
	after, err = renderTree(batch.tree)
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
