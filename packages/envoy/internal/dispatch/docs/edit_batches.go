package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (s *Service) prevalidateLiveOperations(ctx context.Context, tx pgx.Tx, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition, actor model.Actor, working stillWorking) (*prevalidatedBatch, error) {
	read, rendered, err := s.prevalidationTree(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	tree, err := s.withPlacesDecided(ctx, tx, artifactID, read)
	if err != nil {
		return nil, err
	}
	start := newBatchTree(tree).answeredBy(s.codec)
	start.rendered = rendered
	if err := askEditor(ctx, start, agentChanges(ops)); err != nil {
		return nil, err
	}
	prevalidated, err := s.prevalidateOperations(ctx, artifactID, start, ops, *precondition, working)
	if err != nil {
		return nil, s.qualifyPlacementRetries(ctx, tx, artifactID, tree, &batchWrite{ops: ops, precondition: precondition, working: working, asRead: read, codec: s.codec}, actor, func() (string, error) {
			return documentMarkdown(tree)
		}, func() (*crdt.Doc, error) { return s.joinRead(ctx, artifactID) }, err)
	}
	if tree != read {
		prevalidated.asRead, err = s.tableSnapshotsOf(ctx, read, ops, working)
	}
	return prevalidated, err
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

func (s *Service) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (EditOutcome, error) {
	if edit := preloadedEditOf(ctx, artifactID); edit != nil && edit.overtakenByInstall() {
		accesslog.EditOf(ctx).WorkedAgain(accesslog.EditNewSchema)
	}
	outcome, err := s.applyOps(ctx, artifactID, ops, actor, precondition)
	if err == nil && actor.Kind == "session" {
		if write := joinedLiveWrite(ctx, artifactID); write != nil {
			write.keepsOpen = true
		}
	}
	return outcome, err
}

func (s *Service) applyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (EditOutcome, error) {
	ctx = withCallerContent(ctx, s.safeDeleteHooks, precondition)
	tx, joined := txFromContext(ctx)
	if !joined {
		return EditOutcome{}, errUnjoined
	}
	working := s.stillWorkingIn(ctx)
	if !precondition.ChecksContent() {
		removal := model.RemovalNeedsNoToken
		if precondition != nil {
			removal = precondition.Removal
		}
		return s.applyOpsUnconditional(ctx, artifactID, ops, actor, removal, working)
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
	write := batchWrite{ops: ops, precondition: precondition, working: working, codec: s.codec}
	if HasTableAnchorMutation(ops) {
		prevalidated, err := s.prevalidateLiveOperations(ctx, tx, artifactID, ops, precondition, actor, s.stillWorkingIn(ctx))
		if err != nil {
			return EditOutcome{}, fmt.Errorf("prevalidate live document operations: %w", err)
		}
		write.prevalidated = prevalidated
		s.releasePassedFork(ctx, joinedLiveWrite(ctx, artifactID))
	}
	err := s.applyLiveOperation(ctx, artifactID, actor, write.options(), func(doc *crdt.Doc, current pmdoc.ValidDocument, previous func() (*pmdoc.RenderedDocument, error), transact func(func(*crdt.Transaction))) error {
		fragment := doc.GetXmlFragment(fragmentName)
		since := authoredClock(ctx, artifactID, doc)
		var mutationErr error
		transact(func(transaction *crdt.Transaction) {
			start, err := s.editTree(current, func() (*pmdoc.Node, error) { return treeOfTransaction(transaction, fragment) })
			if err != nil {
				mutationErr = err
				return
			}
			tree := start.node
			start.asRead, start.rendered = write.asRead, s.renderingToEdit(joinedLiveWrite(ctx, artifactID), previous)
			stamped, unguarded, err := write.runGuarded(ctx, start)
			if err != nil {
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
				return s.registerStampedAskBlocks(ctx, artifactID, stamped)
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
	removal      model.RemovalRule
	prevalidated *prevalidatedBatch
	working      stillWorking
	asRead       *pmdoc.Node
	edited       pmdoc.ValidDocument
	codec        doctext.Codec
	text         *codecText
}

func (w *batchWrite) runGuarded(ctx context.Context, start *batchTree) (stamped []stampedAsk, unguarded []model.EditBlockPrecondition, err error) {
	read := cmp.Or(w.asRead, start.node)
	if err := checkEditPrecondition(read, *w.precondition); err != nil {
		return nil, nil, adviseRemovedPreconditionBlock(ctx, start, w.ops, err)
	}
	if err := checkReviewedDocument(ctx, read, w.precondition.Document); err != nil {
		return nil, nil, err
	}
	stamped = stampAskBlockIDs(start.node)
	w.batch, unguarded, err = w.run(ctx, start)
	return stamped, unguarded, err
}

func (w *batchWrite) run(ctx context.Context, start *batchTree) (editBatch, []model.EditBlockPrecondition, error) {
	var placed, asRead []tableAnchorSnapshot
	if first := w.prevalidated; first != nil {
		if first.serves(start) {
			unguarded, err := first.coverage.unguarded(start)
			return first.batch, unguarded, err
		}
		placed, asRead = first.snapshots, first.asRead
	}
	if err := askEditor(ctx, start, agentChanges(w.ops)); err != nil {
		return editBatch{}, nil, err
	}
	return applyGuardedBatch(start, w.ops, *w.precondition, checkTableSnapshots(placed, asRead), w.working)
}

func (w *batchWrite) options() liveWriteOptions {
	return liveWriteOptions{rendered: &w.written, refuse: w, capRebuild: capRebuildEdit, asRead: &w.asRead}
}

func (w *batchWrite) measure(written renderedTree, markdown string) (pmdoc.DocumentSize, error) {
	switch {
	case w.reading.Known() && markdown == written.markdown:
		return w.reading.Size(markdown), nil
	case w.text != nil:
		return w.text.measured(markdown)
	case markdown != written.markdown:
		return measuredByGo(markdown)
	case w.batch.kept == nil:
		w.batch.kept = &pmdoc.WrittenReadBack{}
	}
	return pmdoc.MeasureRendering(written.tree, markdown, w.batch.kept), nil
}

func (w *batchWrite) readChanges(before *pmdoc.RenderedDocument, written renderedTree) pmdoc.TextReading {
	if before == nil || written.runs == nil {
		return pmdoc.TextReading{}
	}
	after := &pmdoc.RenderedDocument{Tree: written.tree, Markdown: written.markdown, Offsets: written.offsets, Layout: written.layout}
	if w.text != nil {
		if w.batch.editor == nil || w.written.droppedLinks > 0 || before.ReadsAcrossBlocks() || after.ReadsAcrossBlocks() || !slices.Equal(footnoteNames(before), footnoteNames(after)) {
			return pmdoc.TextReading{}
		}
		return written.layout.Reading()
	}
	return before.ReadChanges(after, written.runs, w.batch.kept)
}

func footnoteNames(document *pmdoc.RenderedDocument) []string {
	var names []string
	for _, label := range document.Layout.FootnoteLabels() {
		names = append(names, pmdoc.FootnoteLabelKey(label))
	}
	slices.Sort(names)
	return names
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
	var verdict pmdoc.StoredVerdict
	var err error
	if w.text != nil {
		verdict, err = pmdoc.RefuseMisreadStoredBy(w.text, before, previous, written.tree, written.markdown)
	} else {
		verdict, err = pmdoc.RefuseMisreadStored(before, previous, written.tree, written.markdown, w.batch.kept)
	}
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
	return writtenBatch(ctx, batch, ops, previous, working)
}

func writtenBatch(ctx context.Context, batch editBatch, ops int, previous func() (*pmdoc.RenderedDocument, error), working stillWorking) (EditOutcome, pmdoc.ValidDocument, renderedTree, error) {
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
	rendered, runs, err := batch.rendered(ctx, written, previous)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, renderedTree{}, err
	}
	outcome.Written = batch.readBack(rendered.Tree, rendered.Markdown, rendered.Offsets)
	return outcome, written, renderedTree{tree: rendered.Tree, markdown: rendered.Markdown, offsets: rendered.Offsets, layout: rendered.Layout, runs: runs, token: outcome.Token}, nil
}

func (b editBatch) rendered(ctx context.Context, written pmdoc.ValidDocument, previous func() (*pmdoc.RenderedDocument, error)) (*pmdoc.RenderedDocument, []pmdoc.BlockRun, error) {
	if b.editor != nil {
		rendered, err := b.editor.rendered(ctx)
		if err != nil {
			return nil, nil, err
		}
		return rendered, b.editor.before.RunsTo(rendered.Tree), nil
	}
	before, err := previous()
	if err != nil {
		before = nil
	}
	return renderedAfter(before, pmdoc.ServedSchema(), written)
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
		if w.asRead != nil {
			if w.outcome.Token, err = nodeToken(w.asRead); err != nil {
				return EditOutcome{}, err
			}
		}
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

func (s *Service) applyOpsUnconditional(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, removal model.RemovalRule, working stillWorking) (EditOutcome, error) {
	if len(ops) == 0 {
		token, err := s.currentToken(ctx, artifactID)
		if err != nil {
			return EditOutcome{}, err
		}
		return EditOutcome{Token: token}, nil
	}
	write := batchWrite{ops: ops, removal: removal, working: working, codec: s.codec}
	err := s.applyLiveOperation(ctx, artifactID, actor, write.options(), func(doc *crdt.Doc, current pmdoc.ValidDocument, previous func() (*pmdoc.RenderedDocument, error), transact func(func(*crdt.Transaction))) error {
		fragment := doc.GetXmlFragment(fragmentName)
		since := authoredClock(ctx, artifactID, doc)
		start, err := s.editTree(current, func() (*pmdoc.Node, error) { return treeOf(doc) })
		if err != nil {
			return err
		}
		tree := start.node
		start.rendered = s.renderingToEdit(joinedLiveWrite(ctx, artifactID), previous)
		stamped := stampAskBlockIDs(tree)
		if err := askEditor(ctx, start, agentChanges(ops)); err != nil {
			return err
		}
		if write.batch, err = applyUnguardedBatch(start, ops, write.removal, func(tree *batchTree, op model.EditOp) error {
			return s.validateTableEditAnchors(ctx, artifactID, tree, op)
		}, working); err != nil {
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
				updateErr = s.registerStampedAskBlocks(ctx, artifactID, stamped)
			})
			return updateErr
		})
	})
	return write.answer(ctx, err)
}

func (s *Service) renderingToEdit(write *liveWrite, previous func() (*pmdoc.RenderedDocument, error)) *pmdoc.RenderedDocument {
	if _, rules := editorOf(s.codec); rules {
		if rendered, err := previous(); err == nil {
			return rendered
		}
	}
	return write.rendered
}

func (s *Service) editTree(current pmdoc.ValidDocument, read func() (*pmdoc.Node, error)) (*batchTree, error) {
	start, err := editTree(current, read)
	if err != nil {
		return nil, err
	}
	return start.answeredBy(s.codec), nil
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

func (s *Service) registerStampedAskBlocks(ctx context.Context, room string, stamped []stampedAsk) error {
	if len(stamped) == 0 {
		return nil
	}
	write, ledger := joinedLiveWrite(ctx, room), ledgerFrom(ctx)
	renamed := make(map[string]struct{}, len(stamped))
	for _, ask := range stamped {
		renamed[ask.minted] = struct{}{}
	}
	state := s.lockState(room)
	unstored := state.unstoredAskAuthors()
	s.unlockState(room, state)
	carried, err := carriedAskAuthors(ctx, ledger.tx, room, stamped, unstored)
	if err != nil {
		return err
	}
	ledger.stageRenamedAsks(write, renamed, carried)
	return nil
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
