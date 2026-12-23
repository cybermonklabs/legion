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
	form       pmdoc.Form
	retries    bool
	loss       *lossCheck
	// kept for one release: decisions-step
	decisionsStep bool
	logger        *slog.Logger
}

func (op *liveOperation) retriesInBaseForm(tree *pmdoc.Node) bool {
	return op.retries && pmdoc.BaseFormDiffers(tree)
}

func inBaseForm(form pmdoc.Form) pmdoc.Form {
	based := pmdoc.BaseForm.Within(form.Room())
	if form.IsUnspelled() {
		based = based.Unspelled()
	}
	return based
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
	// What an earlier operation of the transaction spelled and did not record goes: this
	// operation's own spelling is the only one its record takes.
	write.spelled = nil
	return liveOperation{tx: tx, write: write, fork: fork, read: write.forkRead, loss: write.loss, logger: s.logger}, nil
}

func (op *liveOperation) abandon() {
	if !op.panicked && (op.recorded || len(op.updates) == 0) {
		return
	}
	op.write.releaseFork()
	op.write.addedAskBlockIDs, op.write.renamedAskBlockIDs, op.write.carriedAskAuthors = nil, nil, nil
	op.write.loss = op.loss
	op.write.spelled = nil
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
		switch {
		case op.write.spelled.changed() && !op.form.IsUnspelled():
			return &formRetry{refusal: refusal, next: op.form.Unspelled()}
		case op.retriesInBaseForm(rendered.tree):
			return &formRetry{refusal: refusal, next: inBaseForm(op.form)}
		// kept for one release: decisions-step
		case op.capRebuild == capRebuildNone && !op.decisionsStep:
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
	op.write.tree, op.write.markdown, op.write.offsets, op.write.losses, op.write.base = rendered.tree, rendered.markdown, rendered.offsets, rendered.losses, rendered.base
	if _, err := s.writeVersionTx(ctx, op.tx, op.write.artifactID, rendered, actor, nil); err != nil {
		return fmt.Errorf("refresh transactional document anchors: %w", err)
	}
	op.write.anchorsTree = rendered.tree
	op.write.updates = append(op.write.updates, update)
	op.write.versions = append(op.write.versions, version)
	op.write.renderings = append(op.write.renderings, rendering)
	if spelled := op.write.spelled; spelled != nil {
		ledgerFrom(ctx).stageLosses(op.write.artifactID, spelled.path, spelled.spelling.Losses)
		op.write.spelled = nil
	}
	op.recorded = true
	return nil
}

func (s *Service) applyLive(ctx context.Context, artifactID string, actor model.Actor, mutate func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction)), form pmdoc.Form) error) error {
	return s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{}, mutate)
}

type liveWriteOptions struct {
	rendered   *renderedTree
	capRebuild capRebuildKind
	// kept for one release: decisions-step
	decisionsStep bool
	refuse        *batchWrite
}

// Each form a retry names holds more than the form it was refused in - a room, the base's form,
// the tree as written - so the runs end.
func (s *Service) applyLiveOperation(ctx context.Context, artifactID string, actor model.Actor, opts liveWriteOptions, mutate func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction)), form pmdoc.Form) error) error {
	form := pmdoc.Form{}
	for {
		err := s.applyLiveOperationIn(ctx, artifactID, actor, form, opts, mutate)
		var retry *formRetry
		if !errors.As(err, &retry) {
			return err
		}
		if retry.next == form {
			return retry.refusal
		}
		form = retry.next
	}
}

func (s *Service) applyLiveOperationIn(ctx context.Context, artifactID string, actor model.Actor, form pmdoc.Form, opts liveWriteOptions, mutate func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction)), form pmdoc.Form) error) error {
	op, err := s.openLiveOperation(ctx, artifactID)
	if err != nil {
		return err
	}
	defer op.abandon()
	op.capRebuild = opts.capRebuild
	// kept for one release: decisions-step
	op.decisionsStep = opts.decisionsStep
	if form == (pmdoc.Form{}) {
		if foreseen, ok := spellRunFrom(ctx).foreseenForm(artifactID, op.fork.StateVector()); ok {
			form = foreseen
		}
	}
	op.form, op.retries = form, !form.Base()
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
	rendered := startErr != nil
	start := func() error {
		if !rendered {
			if beforeKnown {
				knownPath.Add(1)
			} else {
				beforeMarkdown, _, _, startErr = s.searchesOf(ctx).documentRendering(before)
				s.renderPaths.beforeRendered.Add(1)
			}
			rendered = true
		}
		return startErr
	}
	margin, mutateErr := op.change(func() error {
		return mutate(fork, before, func(inner func(*crdt.Transaction)) { fork.Transact(inner) }, form)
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
	tree, err := s.readForkTree(fork)
	var markdown string
	var offsets []pmdoc.BlockOffset
	var layout *pmdoc.Layout
	written := opts.rendered
	if written == nil {
		written = write.spelled.rendering()
	}
	took := false
	if err == nil {
		markdown, offsets, layout, took, err = writtenRendering(s.searchesOf(ctx), written, op.read.warm(), tree)
	}
	if err != nil {
		return joinedSchemaError(err, start)
	}
	var losses []pmdoc.Loss
	if took {
		losses = written.losses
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
	var added map[string]struct{}
	if contentChanged {
		added = addedAskBlockIDs(before.Node(), tree.Node())
	}
	if contentChanged && (!took || write.spelled == nil) {
		s.logUnspelledLosses(s.searchesOf(ctx), artifactID, tree.Node(), write.spelled)
	}
	excused, err := s.refuseWrittenTree(ctx, op.tx, artifactID, growth{before: beforeMarkdown, after: markdown, unchanged: unchanged, margin: margin, anchors: anchorWatch{before: weighedFrom, after: tree.Node()}, serverState: func() bool {
		return weighedFrom != nil && tree.Node().EqualOutsideServerState(weighedFrom)
	}, boundRefused: func(refusal error) error {
		return s.admitPastTheBound(refusal, op, weighedFrom, tree.Node())
	}}, renderedTree{tree: tree.Node(), markdown: markdown, offsets: offsets}, write.spelled, opts.refuse)
	if err != nil {
		return err
	}
	before, weighedFrom = pmdoc.ValidDocument{}, nil
	var rendering publishedRendering
	if op.read.warm() {
		rendering = publishedRendering{forkReadMark: op.read, rendered: layoutRenderingWith(markdown, offsets, layout), forkVector: fork.StateVector()}
	}
	if err := s.recordLiveOperation(ctx, &op, actor, renderedTree{tree: tree.Node(), markdown: markdown, offsets: offsets, losses: losses, base: took && written.base}, contentChanged, rendering); err != nil {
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

// The stored text is judged on the tree as written, not its spelling (spelled), whether or not the
// spelling lost anything: the spelling's tree is what its rendering reads back as
// (pmdoc.DocumentSpelling.Tree), so a misread no writer spells, such as an emptied task item,
// already stands in it, and judging it would take the misread as written.
func (s *Service) refuseWrittenTree(ctx context.Context, tx pgx.Tx, artifactID string, g growth, written renderedTree, spelled *stagedSpelling, judge *batchWrite) ([]pmdoc.StoredMisread, error) {
	if err := refuseGrowth(g); err != nil {
		return nil, err
	}
	prior := g.anchors.before
	var excused []pmdoc.StoredMisread
	if judge != nil && !g.unchanged {
		judged, stored, previous := written.tree, written.markdown, g.before
		switch {
		case spelled.changed():
			judged = boundedAsStored(spelled.written, spelled.spelling)
		case spelled != nil && spelled.spelling.Held == nil:
			judged = spelled.written
		}
		searches := s.searchesOf(ctx)
		stored, previous, err := searches.judgedTexts(prior, judged, spelled.changed(), stored, previous)
		if err != nil {
			return nil, err
		}
		excused, err = judge.judgeStored(searches, prior != nil, previous, judged, stored)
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

func boundedAsStored(written *pmdoc.Node, spelling pmdoc.DocumentSpelling) *pmdoc.Node {
	bounded := map[string]bool{}
	for _, loss := range spelling.Losses {
		if loss.Cut {
			bounded[loss.BlockID] = true
		}
	}
	if spelling.Held != nil {
		for _, id := range spelling.Held.Blocks {
			bounded[id] = true
		}
	}
	if len(bounded) == 0 || spelling.Tree == nil || spelling.Tree == written {
		return written
	}
	stored := make(map[string]*pmdoc.Node, len(spelling.Tree.Children))
	for _, block := range spelling.Tree.Children {
		if id := block.ID(); id != "" {
			stored[id] = block
		}
	}
	next := *written
	next.Children = slices.Clone(written.Children)
	for index, block := range next.Children {
		held, ok := stored[block.ID()]
		if !ok {
			continue
		}
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if bounded[node.ID()] {
				next.Children[index] = held
			}
			return next.Children[index] != held
		})
	}
	return &next
}

func (w writeSearches) judgedTexts(prior, judged *pmdoc.Node, spelled bool, stored, previous string) (string, string, error) {
	var err error
	if spelled {
		if stored, err = w.lossyAsBaseBytes(judged); err != nil {
			return "", "", err
		}
	}
	if prior == nil {
		return stored, previous, nil
	}
	losses, err := w.nearestLosses(prior)
	if err != nil {
		return "", "", err
	}
	if len(losses) > 0 {
		if previous, err = w.lossyAsBaseBytes(prior); err != nil {
			return "", "", err
		}
	}
	return stored, previous, nil
}

func (w writeSearches) judgementSearches(prior, written *pmdoc.Node, spelling pmdoc.DocumentSpelling) {
	_, _, _ = w.judgedTexts(prior, boundedAsStored(written, spelling), len(spelling.Losses) > 0, "", "")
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
				}, retry.batch.before, blockReadBacks{w: s.searchesOf(ctx)})
				if checkErr != nil {
					return checkErr
				}
			}
			if precondition != nil {
				if _, checkErr := checkEditPrecondition(before, *precondition); checkErr != nil {
					return checkErr
				}
				if _, checkErr := requirePreconditionCoverage(s.searchesOf(ctx), newBatchTree(retry.batch.beforeTree), retry.ops, *precondition, retry.batch.before); checkErr != nil {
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
			if err := writeSeeds(ctx, artifactID).seed(retry.valid.Node()); err != nil {
				return err
			}
			spelling, renderErr := s.spellInRun(ctx, artifactID, pathEdit, pmdoc.Form{}, retry.valid.Node())
			if errors.Is(renderErr, errSpellBeforeLock) {
				return renderErr
			}
			valid, markdown, offsets := retry.valid, spelling.Markdown, spelling.Offsets
			switch {
			case renderErr != nil:
				renderErr = renderTreeError(renderErr)
			case !spelling.Rendered:
				markdown, offsets, _, renderErr = s.searchesOf(ctx).documentRendering(retry.valid)
			default:
				countDocumentRender(markdown)
				if spelling.Tree != retry.valid.Node() {
					valid, renderErr = pmdoc.ValidateDocument(spelling.Tree, "EncodeTokenJSON")
				}
			}
			if renderErr != nil {
				return joinedSchemaError(renderErr, func() error { return outside })
			}
			judge := batchWrite{ops: retry.ops, batch: retry.batch, valid: valid}
			if _, checkErr := s.refuseWrittenTree(ctx, tx, artifactID, growth{
				before: beforeMarkdown, after: markdown, unchanged: beforeMarkdown == markdown,
				anchors:     anchorWatch{before: prior},
				serverState: func() bool { return prior != nil && valid.Node().EqualOutsideServerState(prior) },
			}, renderedTree{tree: valid.Node(), markdown: markdown, offsets: offsets}, &stagedSpelling{written: retry.valid.Node(), spelling: spelling}, &judge); checkErr != nil {
				return checkErr
			}
			live, forkErr := fork()
			if forkErr != nil {
				return forkErr
			}
			return refuseUnwritableRetry(live, valid, retry.batch.beforeTree)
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

// ErrUnkeptBlockIDs is why a placement refusal names no anchor: the tree the request read holds a
// block with no id the document keeps, or an id more than one block carries, which the edit gives
// a fresh id before its batch runs (qualifyPlacementRetries).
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

func writtenRendering(w writeSearches, written *renderedTree, warm bool, tree pmdoc.ValidDocument) (markdown string, offsets []pmdoc.BlockOffset, layout *pmdoc.Layout, took bool, err error) {
	if written != nil && written.tree != nil && (written.layout != nil || written.base || !warm) &&
		written.tree.EqualWithBlockIDs(tree.Node()) {
		return written.markdown, written.offsets, written.layout, true, nil
	}
	markdown, offsets, layout, err = w.documentRendering(tree)
	if !warm {
		layout = nil
	}
	return markdown, offsets, layout, false, err
}

func (s *Service) logUnspelledLosses(w writeSearches, artifactID string, tree *pmdoc.Node, spelled *stagedSpelling) {
	losses, err := w.nearestLosses(tree)
	if errors.Is(err, errSpellBeforeLock) {
		return
	}
	if err != nil {
		s.log().Error("dispatch: cannot read the losses of a tree its writer did not spell",
			"artifact", artifactID, "error", LoggedError(err))
		return
	}
	if len(losses) == 0 {
		return
	}
	var stagedLosses []pmdoc.Loss
	if spelled != nil {
		stagedLosses = spelled.spelling.Losses
	}
	for _, loss := range unstagedLosses(losses, stagedLosses) {
		s.log().Error("dispatch: a write stored a tree its writer did not spell, in its nearest spelling",
			"artifact", artifactID, "writer", loss.Writer, "shape", loss.Shape, "block", loss.BlockID)
	}
}

// A loss is the node's (block, writer, shape), and inline nodes share their block's id, so one
// paragraph can lose two nodes of the same writer and shape: each staged loss covers one of them.
func unstagedLosses(losses, staged []pmdoc.Loss) []pmdoc.Loss {
	type lossNode struct{ blockID, writer, shape string }
	nodeOf := func(loss pmdoc.Loss) lossNode { return lossNode{loss.BlockID, loss.Writer, loss.Shape} }
	covered := make(map[lossNode]int, len(staged))
	for _, loss := range staged {
		covered[nodeOf(loss)]++
	}
	var unstaged []pmdoc.Loss
	for _, loss := range losses {
		if covered[nodeOf(loss)] > 0 {
			covered[nodeOf(loss)]--
			continue
		}
		unstaged = append(unstaged, loss)
	}
	return unstaged
}

func (s *Service) admitPastTheBound(refusal error, op liveOperation, before, after *pmdoc.Node) error {
	if op.form.Room() > 0 {
		if op.retriesInBaseForm(after) {
			return &formRetry{refusal: refusal, next: inBaseForm(op.form)}
		}
		return refusal
	}
	written := after
	if op.write.spelled != nil {
		written = op.write.spelled.written
	}
	baseBefore := ""
	if before != nil {
		var err error
		if baseBefore, err = pmdoc.BaseBytes(before); err != nil {
			return refusal
		}
	}
	baseAfter, err := pmdoc.BaseBytes(written)
	if err != nil {
		return refusal
	}
	if baseRefusal := weighRendering(baseBefore, baseAfter); baseRefusal != nil {
		return baseRefusal
	}
	return &formRetry{refusal: refusal, next: op.form.Within(max(pmdoc.MaxDocumentBytes, len(baseBefore)))}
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
			rendered.markdown, rendered.offsets, _, readErr = s.searchesOf(ctx).documentRendering(valid)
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

// WithPointerCaller carries the authenticated caller separately from the actor the document
// records. The recorded actor must stay comparable to one loaded from storage.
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

// SeedRendering is the markdown a new document's seed of markdown stores, or the refusal that seed
// makes of the text before it writes anything (SeedText): the steps of the seed that read nothing
// but the text - its parse, its asks' content rule, its render, the weigh of that rendering
// against the limits one document holds (weighRendering), the rules of `ci_check` and `ci_repo`
// that read the attributes alone (refuseCICheckText), and a check's branches list
// (refuseCheckBranches, INVALID_CHECK_BRANCHES). It reads and writes nothing. The markdown
// round trip asked for a new document's refusals answers from it, so every refusal the seed makes
// of a text alone is the round trip's too, in the same words, and the seed makes these before any
// check that reads the database.
func (s *Service) SeedRendering(ctx context.Context, markdown string) (string, error) {
	seeded, _, _, _, err := s.seedRendering(ctx, "", markdown)
	return seeded.markdown, err
}

func (s *Service) seedRendering(ctx context.Context, artifactID, markdown string) (renderedTree, pmdoc.Form, pmdoc.WrittenReadBack, []pmdoc.Loss, error) {
	tree, read, err := s.searchesOf(ctx).parseWrittenReplacing(nil, markdown)
	if err != nil {
		return renderedTree{}, pmdoc.Form{}, pmdoc.WrittenReadBack{}, nil, err
	}
	if err := validateWrittenAskBlocks(tree); err != nil {
		return renderedTree{}, pmdoc.Form{}, pmdoc.WrittenReadBack{}, nil, &ErrInvalidAskBlock{Reason: err}
	}
	seeded, form, losses, err := s.seedInForm(ctx, artifactID, pathSeed, tree)
	if err != nil {
		return renderedTree{}, pmdoc.Form{}, pmdoc.WrittenReadBack{}, nil, asWrittenRefusal(markdown, err)
	}
	if seeded.tree != tree {
		read = pmdoc.WrittenReadBack{}
	}
	checks := checkBlockNodes(seeded.tree)
	if err := refuseCICheckText(introducedCIChecks(checks, nil)); err != nil {
		return renderedTree{}, pmdoc.Form{}, pmdoc.WrittenReadBack{}, nil, err
	}
	if err := refuseCheckBranches(checks, nil); err != nil {
		return renderedTree{}, pmdoc.Form{}, pmdoc.WrittenReadBack{}, nil, err
	}
	return seeded, form, read, losses, nil
}

func (s *Service) seedInForm(ctx context.Context, artifactID, path string, tree *pmdoc.Node) (renderedTree, pmdoc.Form, []pmdoc.Loss, error) {
	form := pmdoc.Form{}
	within := form.Within(pmdoc.MaxDocumentBytes)
	seeded, spelling, err := s.spelledSeed(ctx, artifactID, path, within, tree)
	if err != nil {
		return renderedTree{}, form, nil, err
	}
	plain := seeded.markdown
	if spelling.Fitted {
		plain = spelling.Unbound
	}
	weighs := s.searchesOf(ctx)
	refusal := weighs.weighRendering("", plain)
	if refusal == nil {
		return seeded, form, spelling.Losses, nil
	}
	base, err := pmdoc.BaseBytes(tree)
	if err != nil {
		return renderedTree{}, form, nil, refusal
	}
	if err := weighs.weighRendering("", base); err != nil {
		return renderedTree{}, form, nil, err
	}
	form = within
	// A spelling the bound did not bring within is the one just refused.
	if spelling.Fitted && weighs.weighRendering("", seeded.markdown) == nil {
		return seeded, form, spelling.Losses, nil
	}
	if !pmdoc.BaseFormDiffers(tree) {
		return renderedTree{}, form, nil, refusal
	}
	form = pmdoc.BaseForm.Within(pmdoc.MaxDocumentBytes)
	if seeded, spelling, err = s.spelledSeed(ctx, artifactID, path, form, tree); err != nil {
		return renderedTree{}, form, nil, err
	}
	if err := weighs.weighRendering("", seeded.markdown); err != nil {
		return renderedTree{}, form, nil, err
	}
	return seeded, form, spelling.Losses, nil
}

func (s *Service) spelledSeed(ctx context.Context, artifactID, path string, form pmdoc.Form, tree *pmdoc.Node) (renderedTree, pmdoc.DocumentSpelling, error) {
	spelling, err := s.spellInRun(ctx, artifactID, path, form, tree)
	var refusal *pmdoc.HeldRefusal
	if errors.Is(err, errSpellBeforeLock) || errors.As(err, &refusal) {
		return renderedTree{}, pmdoc.DocumentSpelling{}, err
	}
	if err != nil {
		return renderedTree{}, pmdoc.DocumentSpelling{}, renderTreeError(err)
	}
	if spelling.Rendered {
		countDocumentRender(spelling.Markdown)
		return renderedTree{tree: spelling.Tree, markdown: spelling.Markdown, offsets: spelling.Offsets, base: heldAsBase(spelling)}, spelling, nil
	}
	canonical, offsets, err := s.searchesOf(ctx).renderTreeWithOffsets(spelling.Tree)
	if err != nil {
		return renderedTree{}, pmdoc.DocumentSpelling{}, err
	}
	return renderedTree{tree: spelling.Tree, markdown: canonical, offsets: offsets}, spelling, nil
}

// ReplacementRendering is the markdown the most permissive replacement of a whole document stores
// for markdown, or the refusal every replacement makes of it. That replacement is one over a
// document that already holds what the text holds, so it relaxes every rule a replacement relaxes
// (ReplaceText): it parses the text as such a replacement parses it
// (pmdoc.ParseWrittenAsReplacement), takes it as a write takes it (writtenInput) and renders it,
// and makes none of the steps only a new document's seed makes (seedRendering). Its refusals are
// those every replacement makes, in ReplaceText's words (textRefusalError): the parse's element
// budget, its schema and its read-back, the refusal of an ask that breaks its content rule in a
// text whose rendering does not read back, which that read-back's refusal names instead
// (askRefusalInstead), and a render that fails. It reads and writes nothing. The markdown round
// trip asked for no new document's refusals answers from it.
func (s *Service) ReplacementRendering(ctx context.Context, markdown string) (string, error) {
	w := s.searchesOf(ctx)
	parsed, _, err := w.parseWrittenAsReplacement(markdown)
	tree, err := writtenInput(markdown, parsed, err)
	if err != nil {
		return "", err
	}
	return w.renderTree(tree)
}

// SeedText writes a new room's first Yjs update inside the caller's artifact
// creation transaction. A new room is loaded from this update on first use.
//
// The seed leaves the document owing a settlement, the one that stamps, indexes and versions what
// it wrote, which its caller schedules once the transaction has committed, unless ctx marks it
// CreateDocument's (withVersionedSeed) and its tree needs none (seedOwesSettlement). Such a seed
// records nothing owed: its append writes no pending-settlement row, as a room's parked bytes
// write none (withUnowedAppend, AppendParkedUpdate), and its commit records no latest edit source
// and leaves its room no record (ledgerSeed.owesNothing). So no resumption, room load or Shutdown
// finds a settlement owed and warms the room for one, and WriteDocumentText answers that the
// document owes none.
func (s *Service) SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (Stored, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return Stored{}, errUnjoined
	}
	seeded, form, read, losses, err := s.seedRendering(ctx, artifactID, markdown)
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
	update, err := encodeDocumentTreeHolding(form, seeded.tree, nil, nil)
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
	ledgerFrom(ctx).stageLosses(artifactID, pathSeed, losses)
	ledgerFrom(ctx).wroteReadBack(artifactID, read)
	ledgerFrom(ctx).wroteWholeText(artifactID, seeded.markdown, seeded.tree, false)
	return Stored{Markdown: seeded.markdown, Tree: seeded.tree}, nil
}

type textRefusalError struct{ error }

func (e *textRefusalError) Unwrap() error { return e.error }

// ReplaceText replaces the entire live document tree so connected clients
// receive document uploads as a regular server-side transaction. The precondition names the
// token of the version the caller believes it is replacing and is checked under the write's own
// locks; a replacement that names none is taken unchecked (see below). A replacement whose live
// state would pass the decode cap, because of the items earlier versions deleted, is stored as a
// fresh history of the document while no room of it is open (rebuildUpload).
func (s *Service) ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (Stored, error) {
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
	err = s.applyLiveOperation(ctx, artifactID, actor, liveWriteOptions{rendered: &written, capRebuild: capRebuildUpload}, func(doc *crdt.Doc, start pmdoc.ValidDocument, transact func(func(*crdt.Transaction)), form pmdoc.Form) error {
		fragment := doc.GetXmlFragment(fragmentName)
		valid, err := startTree(start, doc)
		current := valid.Node()
		var currentMarkdown string
		if err == nil {
			currentMarkdown, _, _, err = s.searchesOf(ctx).documentRendering(valid)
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
			if precondition != nil {
				return ErrPreconditionUnavailable
			}
		} else if precondition != nil {
			if _, err := checkEditPrecondition(current, *precondition); err != nil {
				return err
			}
		}
		var target *pmdoc.Node
		target, read, err = s.searchesOf(ctx).parseWrittenReplacing(current, markdown)
		if err != nil {
			return &textRefusalError{err}
		}
		if based := form.Tree(target); based != target {
			target, read = based, pmdoc.WrittenReadBack{}
		}
		spelling, err := s.spellParsedWrite(ctx, artifactID, form, pathReplace, target)
		if err != nil {
			return &textRefusalError{asWrittenRefusal(markdown, err)}
		}
		if spelling.Tree != target {
			target, read = spelling.Tree, pmdoc.WrittenReadBack{}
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
		if spelling.Rendered {
			canonical, offsets, layout = spelling.Markdown, spelling.Offsets, spelling.Layout
		} else if canonical, offsets, layout, err = s.searchesOf(ctx).renderTreeWithLayout(target); err != nil {
			return &textRefusalError{err}
		}
		written = renderedTree{tree: target, markdown: canonical, offsets: offsets, layout: layout, losses: spelledLosses(spelling), base: heldAsBase(spelling)}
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
				if err := writeJudged(form, txn, scratchFragment, target); err != nil {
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
			updateErr = writeJudged(form, transaction, fragment, write)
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
		authors, err := pendingRoomAuthors(ctx, tx, artifactID, joinedLiveWrite(ctx, artifactID))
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

// String names the place as a person counts it: "a code block" for one, "two code blocks" for two,
// and "the front matter" always, since a document inside the schema holds one.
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

// WithPersonScope marks ctx, a document write's context, as a write whose request credential
// holds the person scope, so the write is the person's own (writtenByPerson). A write route records
// a bearer's write as the session the bearer names (api's bearerSessionActor) and drops the
// credential from that actor, so a person's own token and an agent's token give one actor shape:
// only the route, which still holds the credential, can say which it was.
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

// ErrAnsweredAskKept refuses a write that is not a person's own (writtenByPerson) when it would
// take the block of an answered ask out of its document, or retype that block: a person's answered
// decision stays in the document they decided it in, and only a person's own write moves it.
// Nothing of the write is written.
type ErrAnsweredAskKept struct {
	Asks []KeptAsk
}

// KeptAsk is one answered ask a refused write would lose: Ask, the address of its node
// (`dispatch://KEY/ask/<id>`); Question, its question as its row holds it; Block, the address of
// its block; and RetypedTo, the type the write gives that block, or "" for a write that removes it.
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

// Text returns the rendered document the caller sees (readDocument).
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
	return s.readMarkdown(ctx, artifactID, tree)
}

// TextWithToken returns canonical markdown and a token over its full Proof tree,
// including inline marks that canonical Markdown does not render. It answers the markdown and
// the token the document's latest version stored, without reading the document, where that
// version is still the document's state (storedText); otherwise it takes the document's
// rendering or renders the tree readDocument returns (latestText).
func (s *Service) TextWithToken(ctx context.Context, artifactID string) (string, string, error) {
	stored, token, err := s.latestText(ctx, artifactID, true)
	return stored.Text, token, err
}

// TextWithSchemaVersion is the document's text as TextWithToken answers it (latestText), as the
// versions.Stored that a caller that parses the text admits first (versions.Stored.Admit): where
// the document's latest version is still its state (storedText), that version as the store holds
// it, with its renderer version and the schema version it declares, which can be one this build
// does not read; otherwise the document's rendering, or the rendering of the tree readDocument
// returns, with schema version 0 and no renderer version. That rendering is made from the live
// tree, whose read refuses an element this build does not know and names it
// (NewerContentError), so it holds no element to admit.
func (s *Service) TextWithSchemaVersion(ctx context.Context, artifactID string) (versions.Stored, error) {
	stored, _, err := s.latestText(ctx, artifactID, false)
	return stored, err
}

func (s *Service) latestText(ctx context.Context, artifactID string, withToken bool) (versions.Stored, string, error) {
	stored, token, served, err := s.storedText(ctx, artifactID)
	if err != nil || served {
		return stored, token, err
	}
	read, tree, err := s.readDocument(ctx, artifactID)
	switch {
	case err != nil:
		return versions.Stored{}, "", err
	case read != nil:
		return versions.Stored{Text: read.markdown}, read.token, nil
	case tree == nil:
		return versions.Stored{}, "", nil
	case !withToken:
		markdown, err := s.readMarkdown(ctx, artifactID, tree)
		if err != nil {
			return versions.Stored{}, "", err
		}
		return versions.Stored{Text: markdown}, "", nil
	}
	markdown, token, err := s.readTokenTree(ctx, artifactID, tree)
	if err != nil {
		return versions.Stored{}, "", err
	}
	return versions.Stored{Text: markdown}, token, nil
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
	if !s.roomHoldsHead(live, head) {
		unstored, err := s.unstoredShare(artifactID, live)
		if err != nil {
			return nil, nil, false, err
		}
		tree, err := s.storedWithUpdates(ctx, artifactID, unstored)
		return nil, tree, true, err
	}
	if mode != readTreeOnly {
		if rendering := s.renderingOf(live); rendering != nil {
			read, tree, err := rendering.residentRead(ctx, live, mode == readRenderedWithAsks, s.roomReadRendering(artifactID))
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

func (s *Service) roomReadRendering(artifactID string) roomReadRendering {
	return func(ctx context.Context, tree pmdoc.ValidDocument) (*layoutRendering, bool, error) {
		return s.readValidRendering(ctx, artifactID, tree)
	}
}

func (s *Service) readTokenTree(ctx context.Context, artifactID string, tree *pmdoc.Node) (string, string, error) {
	markdown, err := s.readMarkdown(ctx, artifactID, tree)
	if err != nil {
		return "", "", err
	}
	token, err := nodeToken(tree)
	if err != nil {
		return "", "", err
	}
	return markdown, token, nil
}

// Blocks returns each stamped block and its byte range in canonical markdown.
func (s *Service) Blocks(ctx context.Context, artifactID string) ([]model.ArtifactBlock, error) {
	_, blocks, err := s.TextWithBlocks(ctx, artifactID)
	return blocks, err
}

// TextWithBlocks returns the canonical markdown and blocks of one document snapshot
// (readDocument), so their byte ranges index that markdown. The block slice is the
// caller's own: it may write into it (References). A document with no stored state answers ""
// with no blocks, as an empty document does; textWithBlocksAndState tells the two apart.
func (s *Service) TextWithBlocks(ctx context.Context, artifactID string) (string, []model.ArtifactBlock, error) {
	markdown, blocks, _, err := s.textWithBlocksAndState(ctx, artifactID)
	return markdown, blocks, err
}

func (s *Service) textWithBlocksAndState(ctx context.Context, artifactID string) (markdown string, blocks []model.ArtifactBlock, hasState bool, err error) {
	read, tree, err := s.readDocument(ctx, artifactID)
	switch {
	case err != nil:
		return "", nil, false, err
	case read != nil:
		return read.markdown, slices.Clone(read.blocks), true, nil
	case tree == nil:
		return "", nil, false, nil
	}
	markdown, blocks, err = s.readDocumentBlocks(ctx, artifactID, tree)
	return markdown, blocks, err == nil, err
}

// TextWithTokenAndBlocks returns canonical markdown, the whole-document token and blocks of one
// document snapshot (readDocument). A write cannot intervene between the markdown and block
// reads and leave the byte ranges indexing a different string. The block slice is the caller's
// own. A tree the document token cannot encode returns the same error as TextWithToken.
func (s *Service) TextWithTokenAndBlocks(ctx context.Context, artifactID string) (string, string, []model.ArtifactBlock, error) {
	read, tree, err := s.readDocument(ctx, artifactID)
	switch {
	case err != nil:
		return "", "", nil, err
	case read != nil:
		return read.markdown, read.token, slices.Clone(read.blocks), nil
	case tree == nil:
		return "", "", nil, nil
	}
	rendered, err := s.readDocumentTree(ctx, artifactID, tree)
	if err != nil {
		return "", "", nil, err
	}
	if rendered.tokenErr != nil {
		return "", "", nil, rendered.tokenErr
	}
	return rendered.markdown, rendered.token, rendered.blocks, nil
}

func (s *Service) readDocumentBlocks(ctx context.Context, artifactID string, tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	rendered, err := s.readDocumentTree(ctx, artifactID, tree)
	if err != nil {
		return "", nil, err
	}
	return rendered.markdown, rendered.blocks, nil
}

func documentBlocks(tree *pmdoc.Node) (string, []model.ArtifactBlock, error) {
	rendered, err := renderDocumentTree(tree)
	if err != nil {
		return "", nil, err
	}
	return rendered.markdown, rendered.blocks, nil
}

// ReadStoredVersion is stored, a document version as the store holds it (versions.Stored), read
// back into a tree as every read of a stored version that can refuse it reads one
// (versions.Stored.Tree): admitted by the schema version it declares before any parse, then parsed
// as a rendering. A version that declares a schema version this build does not read, or that holds
// an element it does not know, is a NewerContentError, which every route answers 409
// DOC_NEWER_CONTENT; any other refusal is the parser's own error, which each caller answers as it
// answers that refusal (documentSchemaError where it reads a document's tree).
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

// VersionRenderingBlocks is every block of a stored document version, read from that version's
// own markdown rather than the live tree: the version admitted by the schema version it declares
// (versions.Stored.Admit), then parsed as a rendering with a block-id mint of its own
// (pmdoc.ParseRenderingWithBlockIDs), then rendered once into its markdown and its blocks
// (documentBlocks). The markdown it answers is that rendering, which the blocks' byte ranges index.
// The parse reads stored with each CR LF and each lone carriage return written as a line feed
// (pmdoc.LineFeeds), as pmdoc.VersionSource reads a version: both end a line in CommonMark and in
// the browser editor, while the parser ends one at a line feed alone, and a version an older write
// stored can hold them, so its typed block's opening line would keep a carriage return the parser
// refuses. A version with line feeds alone is parsed as stored, with no copy.
// A block whose stored text names its id keeps it, and only a typed block's opening line can name
// one. The mint names the id of every other block from the stored text, line endings and all: its
// n-th id, n from 0, is the name-based UUID (RFC 9562 section 5.5, under versionBlockIDNamespace)
// of the stored text's hex SHA-256, a line feed and n. So one stored text gives each block the
// same id on each read, and two different stored texts mint different ids, a version with CR LF
// line endings other ids than its copy with line feeds alone. That is what lets an unchanged
// version's JSON with include=blocks keep the same bytes on each read, which api's
// conditional-read layer answers
// 304 (conditional_reads.go); a new random id on each read would move those bytes every time. The
// mint is the call's own, so reads on other goroutines share nothing, and n grows on each call, so
// it never answers one id twice and ensureBlockIDs, which asks again on a duplicate, gets a new
// one. No id it mints is one a reader knows from elsewhere: a reader that names an untyped block
// gives it an id from a record of its own (api's blocksAtTheCut, for a read of a document at a
// past time, since the live document holds the present only). A version that declares a schema
// version this build does not read, or holds an element it does not know, is a
// NewerContentError, any other refusal an OutsideSchemaError (documentSchemaError).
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

// VersionBlocks is the typed blocks of a stored document version (VersionRenderingBlocks), with
// the rendering their byte ranges index; it is stored unless a renderer before this build's wrote
// the version otherwise. Only typed blocks are listed, because only a typed block has the same id
// in every read of the version and in every later version that keeps it: an untyped block's id
// is named from the version's text and its place (VersionRenderingBlocks), so it is the same in
// each read of one version and moves with any other change of the text.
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
	return assembleRenderedBlocks(valid, rows, func() (*layoutRendering, error) { return versionTreeRendering(valid) })
}

// Each node of a tree read back from a stored version's markdown carries the rung that markdown
// wrote it at, which a render with no search writes it at again, so it reads back as the version
// did.
func versionTreeRendering(tree pmdoc.ValidDocument) (*layoutRendering, error) {
	markdown, offsets, layout, err := tree.RenderUnsearched()
	countDocumentRender(markdown)
	if err != nil {
		return nil, documentSchemaError(err)
	}
	return layoutRenderingWith(markdown, offsets, layout), nil
}

func versionTreeMarkdown(tree *pmdoc.Node) (string, error) {
	markdown, _, err := pmdoc.RenderUnsearched(tree)
	countDocumentRender(markdown)
	return markdown, documentSchemaError(err)
}

func (s *Service) readDocumentTree(ctx context.Context, artifactID string, tree *pmdoc.Node) (renderedDocument, error) {
	valid, err := pmdoc.ValidateDocument(tree, "TableRows")
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	rows, err := valid.TableRows()
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	return assembleRenderedBlocks(valid, rows, func() (*layoutRendering, error) {
		rendering, _, err := s.readValidRendering(ctx, artifactID, valid)
		return rendering, err
	})
}

type renderedDocument struct {
	markdown string
	blocks   []model.ArtifactBlock
	token    string
	tokenErr error
}

func assembleRenderedBlocks(tree pmdoc.ValidDocument, rows map[string][]pmdoc.TableRow, render func() (*layoutRendering, error)) (renderedDocument, error) {
	tableDescendants, err := tree.TableDescendantIDs()
	if err != nil {
		return renderedDocument{}, documentSchemaError(err)
	}
	tokens := documentTokens(tree)
	if tokens.blocksErr != nil {
		return renderedDocument{}, documentSchemaError(tokens.blocksErr)
	}
	rendered, err := render()
	if err != nil {
		return renderedDocument{}, err
	}
	markdown, offsets := rendered.markdown, rendered.offsets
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

// BlockPath is where the block carrying blockID stands in the document the caller sees.
// A cached read (readDocument) looks it up without walking the tree. When no block carries
// the ID, including in a document with no state, it returns pmdoc.ErrTargetNotFound.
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

// JoinWrite takes the calling transaction's write to artifactID (joinLiveWrite) and changes
// nothing: it has every other process holding a room of the document store that room's updates
// (flushOtherRooms), takes the document owner's advisory lock and then its writer slot, and
// leaves the transaction's later document calls to find the write already open.
//
// It is where a transaction that reads the document under its advisory lock before it writes
// joins its write: a comment or an ask anchored to a mark the document already holds
// (api/anchors.go, resolveAnchor's mark_id branch), which verifies the mark, joins the write,
// pins the version its anchor names, and, for a comment, writes the comment's margin record into
// the same transaction after that (VerifyMark, JoinWrite, SnapshotVersion, ProjectMark - that
// order).
//
// The join comes after VerifyMark, not before it: VerifyMark waits for a mark whose append is
// still in flight and re-reads the document on each of the room's updates (marks.go), and a
// write joined before it would have the first of those reads take the fork under the document's
// advisory lock (readFork, headUnderDocumentLock) and freeze it, so the wait would read the same
// frozen tree while holding the lock the awaited append waits on.
//
// It comes before SnapshotVersion because that is the first call that takes the lock. Without
// the join the version's capture takes it with no write joined (captureLiveTextAndAuthors,
// headUnderDocumentLock), and the transaction's first join - a comment's margin write
// (applyMargin), or nothing at all on an ask, which pins its version over rooms that were never
// asked to store - then asks for the flush while the transaction holds the lock every other
// process's append waits on, so the flush is skipped and the other process's room is never stored
// (roomQueries.ask). The quote branch needs no call: MarkQuote joins the write before anything
// takes the lock.
//
// The write it opens is a write like any other - it waits for the transaction holding the slot,
// refuses a failed room and a shutting-down document - and it records what the read beside that
// owner lock answered (lockArtifactOwner, liveWrite.ownerClosed), which is what sends a comment's
// anchor on a closed issue down the cold fork (closedIssueCommentMark).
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

// SnapshotVersion returns the current immutable version, adding an unnamed version only when the
// live content has changed since the previous one. The version a comment's anchor is pinned to
// under WithCommentMarks is taken on a closed issue's document too. A retired document
// (RetireDocument), read under the owner's lock the version write takes, is given no version: the
// write is refused with a RetiredDocumentError (retiredWriteRefusal).
func (s *Service) SnapshotVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error) {
	return s.snapshotVersion(ctx, artifactID, actor, false, decisionStepCases{})
}

// SettleVersion is SnapshotVersion written as the document's settlement writes its version
// (settlement.commitVersion), inside the caller's joined transaction and under the owner lock it
// holds: the version moves the open approval request as a settlement's does, keeping it with the
// person where it holds the text that person was asked about (MoveApprovalAsk's bySettlement,
// restoresApprovedText): byte for byte, or, where another renderer version stored that text or
// none stamped it, as stored text this build reads as the version's text (readsAs);
// on a closed issue it moves no request and carries no approval
// (versionWrite.closedIssue); and it opens, moves or deletes the edit notice as a settlement's
// version does (settledEditNotice). Under a context its caller marked as a comment's writes
// (WithCommentMarks) it runs owner-verified, so a closed issue's document takes it. It writes the
// version in the caller's transaction, after that transaction's own writes to the document, so
// every store built from the latest version - the block index and its block texts, the mentions'
// excerpts, and document_search and the issue's search vector, which the version's insert
// triggers - holds the document as those writes leave it when the transaction commits, where the
// settlement those writes arm would write the same version a settle delay later.
//
// It is that same version. The settlement versions the document when an update since the latest
// version changed its content and the latest version does not hold the rendering
// (latestVersionRow.holds: byte for byte, or, for a version another renderer version wrote or
// none stamped, as markdown this build reads as that rendering); a snapshot when the latest
// version does not hold the rendering and, where this renderer version wrote that version, an
// update since changed the content or its markdown does not read as the rendering
// (snapshotVersion). For a transaction that changed the content itself, both rules come to the
// latest version not holding the rendering. A renderer change alone writes no version under
// either rule, since the latest version holds the same tree in another renderer version's
// spelling (TestSettlementWritesNoVersionForAnotherRendererVersionsSpellingOfTheSameTree).
// It names no version, and keeps no editor of a closed issue's
// (versionWrite.keptEditor): the version credits this transaction's writer, whose change it holds,
// so its credit is never only a kept editor (settlementVersionCredit.kept). Its approval move and
// carry are the ones the settlement's version of the same text would make. The settlement
// the transaction's writes armed still runs: it finds no content changed since this version
// (contentChangedSinceVersion) and writes none, and it keeps what this leaves to it - the block-id
// stamp, the ask blocks' repairs and the document's pending-settlement row, with the editor a
// closed issue keeps past it (clearSettlementPending).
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
	losses, err := rendered.versionLosses(s.searchesOf(ctx))
	if err != nil {
		return VersionResult{}, err
	}
	ledgerFrom(ctx).stageVersionLosses(artifactID, pathSnapshot, losses)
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
	tree, err := pmdoc.ParseRendering(stored)
	if err != nil {
		return "", false
	}
	again, err := versionTreeMarkdown(tree)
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
			markdown, _, err := s.searchesOf(ctx).documentMarkdown(tree)
			return markdown, err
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
	tree, err := s.docTree(ctx, artifactID)
	if err != nil {
		return "", err
	}
	return nodeToken(tree)
}

// ApplyOps resolves every requested operation against the document's one Yjs
// transaction. A conditional edit checks its precondition, resolves the batch,
// and writes the plan inside that transaction, so no live writer can enter the
// check-to-apply window. An edit whose live state would pass the decode cap, because of the items
// the document's earlier versions deleted, is stored as a fresh history of the document while no
// room of it may be open (batchWrite.options, rebuildUpload), and is refused otherwise, as the
// decode cap's ErrDocumentTooLarge, which the route serves as the edit's own refusal
// (isEditRefusal).
func (s *Service) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (EditOutcome, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return EditOutcome{}, errUnjoined
	}
	if precondition == nil {
		return s.applyOpsUnconditional(ctx, artifactID, ops, actor)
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
		token, err := checkEditPrecondition(tree, *precondition)
		if err != nil {
			return EditOutcome{}, err
		}
		return EditOutcome{Token: token}, nil
	}
	var (
		err       error
		outcome   EditOutcome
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
	err = s.applyLiveOperation(ctx, artifactID, actor, write.options(), func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction)), form pmdoc.Form) error {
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
			if len(snapshots) > 0 {
				if err := verifyTableAnchorSnapshots(s.searchesOf(ctx), tree, ops, snapshots, before); err != nil {
					mutationErr = err
					return
				}
			}
			w := s.searchesOf(ctx)
			stamped := stampAskBlockIDs(w, tree)
			if write.batch, err = applyBatch(w, start, ops, nil, before); err != nil {
				mutationErr = err
				return
			}
			unguarded, err := requirePreconditionCoverage(w, start, ops, *precondition, before)
			if err != nil {
				mutationErr = err
				return
			}
			if outcome, write.valid, write.written, mutationErr = s.finishBatch(ctx, artifactID, write.batch, len(ops), dropperOf(ctx, actor), form); mutationErr != nil {
				return
			}
			outcome.UnguardedBlocks = unguarded
			mutationErr = recordInsertedText(ctx, artifactID, "", false, fragment, since, write.batch.writes, func() error {
				if err := form.UpdateDocument(transaction, fragment, write.valid, tree); err != nil {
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

func (w *batchWrite) judgeStored(searches writeSearches, beforeValid bool, previous string, after *pmdoc.Node, markdown string) ([]pmdoc.StoredMisread, error) {
	var before *pmdoc.Node
	if beforeValid {
		before = w.batch.beforeTree
	}
	verdict, err := searches.refuseMisreadStored(before, previous, after, markdown)
	if err != nil {
		return nil, err
	}
	if verdict.Refusal != nil {
		return nil, w.batch.storedRefusal(w.ops, w.valid, verdict)
	}
	return verdict.Excused, nil
}

func (s *Service) finishBatch(ctx context.Context, artifactID string, batch editBatch, ops int, by dropper, form pmdoc.Form) (EditOutcome, pmdoc.ValidDocument, renderedTree, error) {
	var err error
	batch, err = settleBatchTree(batch)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
	}
	batch.tree = form.Tree(batch.tree)
	next := batch.tree
	if dropped := droppedAskBlocks(batch.beforeTree, next); len(dropped) > 0 {
		if err := s.refuseBatchDroppedAskBlocks(ctx, artifactID, dropped, next, by, true); err != nil {
			return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
		}
	}
	spelling, err := s.spellWrite(ctx, artifactID, form, pathEdit, next)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
	}
	batch.tree = spelling.Tree
	outcome, written, err := batch.outcome(ops)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
	}
	if !outcome.Changed {
		return outcome, written, renderedTree{}, nil
	}
	markdown, offsets, layout := spelling.Markdown, spelling.Offsets, spelling.Layout
	if !spelling.Rendered {
		if markdown, offsets, layout, err = s.searchesOf(ctx).documentRendering(written); err != nil {
			return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
		}
	}
	outcome.Written = batch.readBack(written.Node(), markdown, offsets)
	return outcome, written, renderedTree{tree: written.Node(), markdown: markdown, offsets: offsets, layout: layout, losses: spelledLosses(spelling), base: heldAsBase(spelling)}, nil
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
	write := batchWrite{ops: ops}
	err := s.applyLiveOperation(ctx, artifactID, actor, write.options(), func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction)), form pmdoc.Form) error {
		fragment := doc.GetXmlFragment(fragmentName)
		since := authoredClock(ctx, artifactID, doc)
		start, err := editTree(current, func() (*pmdoc.Node, error) { return treeOf(doc) })
		if err != nil {
			return err
		}
		tree := start.node
		stamped := stampAskBlockIDs(s.searchesOf(ctx), tree)
		if write.batch, err = s.applyOperations(ctx, artifactID, start, ops); err != nil {
			return err
		}
		if outcome, write.valid, write.written, err = s.finishBatch(ctx, artifactID, write.batch, len(ops), dropperOf(ctx, actor), form); err != nil {
			return err
		}
		return recordInsertedText(ctx, artifactID, "", false, fragment, since, write.batch.writes, func() error {
			var updateErr error
			transact(func(transaction *crdt.Transaction) {
				if updateErr = form.UpdateDocument(transaction, fragment, write.valid, tree); updateErr != nil {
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

// KeepAskBlockInStep writes ask's state, as the answer, resolve and decline routes leave it, into
// the ask's own block, in the transaction ctx joined, as the release before writes it, at once
// rather than at the document's next settlement, so the settlement the write arms writes a
// version showing it. While another build serves (anotherBuildServes), whose pages read an ask's
// state from its block, it writes the attributes the roll window keeps in step with the asks row
// (rollWindowAskAttributes); an answer the document has no room for, by what one upload may hold
// (answerHasRoom), is written without its words - the block says who answered and when
// (rollWindowAskAttributesWithheld) - and the ask keeps it whole, as the release before writes
// such a block. Once the fleet is one build it writes the ones a version keeps (keptAskState): the
// state, and for an answer who answered and when, which the release before's readers of a stored
// version read the ask's state from, and never the answer's words. An ask with no block, and a
// block the document no longer holds as an ask, are written nothing, and so is a block whose
// document is retired (RetireDocument), read under the document owner's lock
// (retiredUnderOwnerLock): the answer, resolution or decline is taken, and the retired document,
// which takes no new text, gets none. It serves the roll window's write and the form a version
// keeps (root-deletes.txt lists it under stored-ask-state), so it goes with the last of those.
//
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
	err = s.applyLive(ctx, *ask.BlockArtifactID, actor, func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction)), form pmdoc.Form) error {
		valid, err := startTree(current, doc)
		if err != nil {
			return err
		}
		tree := form.Tree(valid.Node())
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
		spelling, err := s.spellWrite(ctx, *ask.BlockArtifactID, form, pathAskBlock, next)
		if err != nil {
			return err
		}
		fragment := doc.GetXmlFragment(fragmentName)
		var updateErr error
		transact(func(transaction *crdt.Transaction) {
			updateErr = form.Update(transaction, fragment, spelling.Tree)
		})
		return updateErr
	})
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return wrapUnlessTooLarge(err, "keep an ask block in step with its ask")
	}
	return nil
}

// NamedVersion records the live document as a deliberately named immutable version. Like
// SeedText and SnapshotVersion it runs inside the caller's joined transaction, which credits
// its authors and publishes its events when it commits (Ledger.Commit). It takes the document
// owner's lock first, the lock its capture's read takes (joinRead) and holds to the version's
// write, and refuses there a closed issue's document (ErrIssueClosed) and a retired document
// (RetireDocument), which takes no new text, with a RetiredDocumentError (retiredWriteRefusal):
// neither is read, so no room of a retired document is loaded for it, and neither is versioned.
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
	losses, err := rendered.versionLosses(s.searchesOf(ctx))
	if err != nil {
		return VersionResult{}, err
	}
	ledgerFrom(ctx).stageVersionLosses(artifactID, pathNamedVersion, losses)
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

func stampAskBlockIDs(w writeSearches, tree *pmdoc.Node) []stampedAsk {
	before := askBlockOrder(tree)
	w.memo().EnsureBlockIDs(tree)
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

func (s *Service) captureLiveTextAndAuthors(ctx context.Context, room string, actor *model.Actor) (renderedTree, authorCapture, error) {
	path := pathSnapshot
	if actor != nil {
		path = pathNamedVersion
	}
	tx, _ := txFromContext(ctx)
	if write := joinedLiveWrite(ctx, room); write != nil {
		return s.captureWrite(ctx, tx, room, path, write, actor)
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
	capture, err := s.capturePendingAuthors(ctx, tx, room, nil, actor, through)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if fromStore {
		capture = capture.withoutInflight(actor)
	}
	if tree, err = storableVersionTree(ctx, tx, room, tree); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := writeSeeds(ctx, room).seed(tree); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	rendered, err := s.versionRendering(ctx, room, path, tree)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	rendered.head = &stored
	return rendered, capture, nil
}

func (s *Service) versionRendering(ctx context.Context, room, path string, tree *pmdoc.Node) (renderedTree, error) {
	spelling, err := s.spellInRun(ctx, room, path, settlementForm, tree)
	switch {
	case errors.Is(err, errSpellBeforeLock):
		return renderedTree{}, err
	case err != nil:
		markdown, offsets, renderErr := pmdoc.RenderUnsearched(tree)
		if renderErr == nil && len(markdown) > pmdoc.MaxDocumentBytes {
			renderErr = err
		}
		return renderedTree{tree: tree, markdown: markdown, offsets: offsets}, renderErr
	case !spelling.Rendered:
		markdown, offsets, renderErr := s.searchesOf(ctx).documentMarkdown(tree)
		return renderedTree{tree: tree, markdown: markdown, offsets: offsets}, renderErr
	}
	countDocumentRender(spelling.Markdown)
	rendered := renderedTree{tree: tree, markdown: spelling.Markdown, offsets: spelling.Offsets, base: heldAsBase(spelling)}
	if spelling.Fitted || spelling.Held != nil {
		rendered.losses = spelledLosses(spelling)
	}
	return rendered, nil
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

func (s *Service) captureWrite(ctx context.Context, tx pgx.Tx, room, path string, write *liveWrite, actor *model.Actor) (renderedTree, authorCapture, error) {
	fork, err := s.forkLive(ctx, write)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	if err := ledgerFrom(ctx).flushThrough(ctx, tx, room, write.point); err != nil {
		return renderedTree{}, authorCapture{}, fmt.Errorf("store the room's updates ahead of a version: %w", err)
	}
	capture, err := s.capturePendingAuthors(ctx, tx, room, write, actor, write.forkSeq)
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
	var tree *pmdoc.Node
	if rendering, reused := s.reuseRendering(write, fork, "capture"); reused {
		if tree, err = storableVersionTree(ctx, tx, room, rendering.tree); err != nil || tree == rendering.tree {
			return rendering, capture, err
		}
	} else {
		valid, err := s.readForkTree(fork)
		if err != nil {
			return renderedTree{}, authorCapture{}, err
		}
		if tree, err = storableVersionTree(ctx, tx, room, valid.Node()); err != nil {
			return renderedTree{}, authorCapture{}, err
		}
	}
	if err := writeSeeds(ctx, room).seed(tree); err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	rendered, err := s.versionRendering(ctx, room, path, tree)
	if err != nil {
		return renderedTree{}, authorCapture{}, err
	}
	return rendered, capture, nil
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
}

func (v latestVersionRow) holds(rendering string) bool {
	return holdsRendering(v.markdown, v.rendererVersion, v.schemaVersion, rendering)
}

func (v latestVersionRow) stored() versions.Stored {
	return versions.Stored{Number: v.Number, Text: v.markdown, RendererVersion: v.rendererVersion, SchemaVersion: v.schemaVersion}
}

// VersionOf is the version a read of it answers, built from the Metadata the accessor reads of its
// row (versions.Version, versions.Newest), since the accessor imports no model: its authors are
// decoded from the JSON the row stores, and authors that decode to no list of actors are an error.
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
	losses   []pmdoc.Loss
	// base says the rendering is the release before's bytes, which no layout of this build's
	// describes: a warm operation takes them with none (writtenRendering), and a read serves them
	// without offering them to its room as reading back as the tree (readValidRendering).
	base bool
}

func (r renderedTree) versionLosses(w writeSearches) ([]pmdoc.Loss, error) {
	if r.losses != nil {
		return r.losses, nil
	}
	return w.nearestLosses(r.tree)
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
	changes, blocks, err := s.indexDocument(ctx, tx, artifactID, version.Number, version.CreatedAt, markdown, rendered, spec.settled)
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
	version, insert, err := versionInsert(artifactID, markdown, authors, number, createdAt, named, summary, cursor, stamp, schemaVersion)
	if err != nil {
		return model.Version{}, err
	}
	if err := write(ctx, tx, insert); err != nil {
		return model.Version{}, err
	}
	if ledger := queueFor(ctx, tx); ledger != nil {
		ledger.queuedVersion(artifactID, latestVersionRow{Version: version, markdown: markdown, docUpdateVersion: cursor, rendererVersion: stamp.Renderer, schemaVersion: schemaVersion})
	}
	return version, nil
}

func versionInsert(artifactID, markdown string, authors []model.Actor, number int, createdAt time.Time, named bool, summary *string, docUpdateVersion int64, stamp RenderStamp, schemaVersion int) (model.Version, WriteStep, error) {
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
	})
	if err != nil {
		return model.Version{}, nil, fmt.Errorf("write document version %d of %s: %w", number, artifactID, err)
	}
	return version, execStep("write document version", statement, args...), nil
}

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
