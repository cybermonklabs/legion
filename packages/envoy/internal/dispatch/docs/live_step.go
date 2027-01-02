package docs

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	stepTries     = 3
	stepItemLimit = maxUpdateItems / 10 * 9
)

type liveStep struct {
	live      *crdt.Doc
	rendering *roomRendering
	seq       uint64
	structs   int
	blocks    *pmdoc.WrittenBlocks
	vector    crdt.StateVector
}

type needsCopy struct{ why accesslog.EditCase }

func (e *needsCopy) Error() string {
	return "the edit cannot write in the open document without a copy of it: " + string(e.why)
}

var (
	errDocumentMoved = errors.New("the open document changed since the edit read it")
	errStepRemains   = errors.New("the open document is not as it was before an edit that failed")
)

func (s *Service) readOpen(edit *preloadedEdit, live *crdt.Doc) (open bool) {
	room, rendering := s.instanceOf(live), s.renderingOf(live)
	if room == nil || rendering == nil {
		return false
	}
	if parks(live) {
		edit.foldFirst = true
		edit.drop(accesslog.EditWaitingUpdate)
		return true
	}
	s.commitHooks.openRead(edit.artifactID)
	var laid *layoutRendering
	live.View(func(*crdt.ApplyView) {
		laid = rendering.withSettledReading()
		s.readInView(edit, room, rendering)
	})
	edit.render(rendering, laid, nil)
	if rendered := edit.rendered; rendered != nil {
		if !rendered.Layout.Reading().Known() {
			rendered.Layout = rendered.Layout.WithReading(pmdoc.ReadWhole(rendered.Tree, rendered.Markdown))
		}
		sum := pmdoc.TextSum(rendered.Markdown)
		edit.text = summedText{markdown: rendered.Markdown, sha256: sum[:]}
	}
	return true
}

func (s *Service) readInView(edit *preloadedEdit, room *roomInstance, rendering *roomRendering) {
	kept := rendering.keptTree()
	s.forkTrees.read.Add(1)
	edit.read, edit.rendered, edit.blocks, edit.ids = markedTree{schema: kept.schema}, nil, nil, kept.ids
	tree, err := pmdoc.ReadUnsharedKeeping(rendering.fragment, kept.schema, kept.nodes)
	if err != nil {
		edit.room = nil
		return
	}
	s.serviceSeams.runCheckKeptTree(rendering.fragment, kept, tree)
	edit.room, edit.seq, edit.read.tree = room, rendering.seq, tree
	edit.blocks = pmdoc.ReadBlocks(rendering.fragment, tree.Node())
}

func (e *preloadedEdit) render(room *roomRendering, laid *layoutRendering, before *pmdoc.RenderedDocument) {
	tree := e.read.tree.Node()
	if tree == nil {
		return
	}
	e.read.tree = e.read.tree.WithBlockIDsAfter(e.ids)
	room.keepBlockIDs(e.read.tree.HeldBlockIDs())
	if laid.madeUnder(e.read.schema) {
		e.rendered = laid.of(tree)
	} else if rendered, err := renderedDocumentOf(e.read.schema, e.read.tree); err == nil {
		e.rendered = rendered
	}
	if rendered := e.rendered; rendered != nil && before != nil && !rendered.Layout.Reading().Known() && before.Schema == rendered.Schema {
		rendered.Layout = rendered.Layout.WithReading(before.ReadChanges(rendered, before.RunsTo(tree), nil))
	}
}

func (s *Service) openStep(ctx context.Context, write *liveWrite) (*liveStep, error) {
	edit := preloadedEditOf(ctx, write.artifactID)
	if edit == nil {
		edit = &preloadedEdit{artifactID: write.artifactID}
	}
	if edit.loaded.Doc != nil || write.fork != nil || write.finished {
		return nil, nil
	}
	if len(write.updates) > 0 {
		accesslog.EditOf(ctx).WorkedAgain(accesslog.EditLaterWrite)
		return nil, nil
	}
	live, _, err := s.roomOfWrite(ctx, write)
	if err != nil || live == nil {
		return nil, err
	}
	step, err := s.stepOn(write, live, edit)
	if err != nil || step == nil {
		return nil, err
	}
	if err := refuseStaleContentAt(ctx, write.deletes); err != nil {
		return nil, err
	}
	s.serviceSeams.runAfterForkRead(write.artifactID)
	s.serviceSeams.runCheckRendering("fork", write)
	return step, nil
}

func (s *Service) stepOn(write *liveWrite, live *crdt.Doc, edit *preloadedEdit) (*liveStep, error) {
	instance, rendering := s.instanceOf(live), s.renderingOf(live)
	structs := live.StructCount()
	switch {
	case instance == nil || rendering == nil:
		edit.drop(accesslog.EditNoOpenTree)
		return nil, nil
	case parks(live):
		edit.drop(accesslog.EditWaitingUpdate)
		return nil, nil
	case structs > stepItemLimit:
		edit.drop(accesslog.EditItemLimit)
		return nil, nil
	}
	credited := write.state.creditSeq.Load()
	s.serviceSeams.runAfterForkAuthorsTake(write.artifactID)
	before, again := edit.rendered, false
	point, read, settles, err := s.atPoint(write.artifactID, live, func(point roomPoint, _ *crdt.ApplyView) {
		if again = edit.room != instance || edit.seq != point.seq || edit.read.schema != pmdoc.ServedSchema(); again {
			s.readInView(edit, instance, rendering)
		}
	})
	if settles {
		s.scheduleSettle(write.artifactID)
	}
	if err != nil {
		return nil, err
	}
	if again {
		edit.render(rendering, read.rendering, before)
	}
	switch {
	case edit.read.tree.Node() == nil || edit.read.schema != pmdoc.ServedSchema():
		edit.drop(accesslog.EditNoOpenTree)
		return nil, nil
	case edit.read.tree.HeldBlockIDs() == nil:
		edit.drop(accesslog.EditBlocksWithoutID)
		return nil, nil
	}
	if after := edit.rendered; after != nil && read.rendering.madeUnder(after.Schema) && read.rendering.markdown == after.Markdown {
		read.rendering = read.rendering.withReading(after.Layout.Reading())
	}
	point.cursor = &instance.cursor
	write.generation = point.cursor.historyGeneration()
	write.point, write.forkSeq, write.forkHold, write.cold = point, credited, &instance.hold, false
	write.forkRead, write.forkRendering, write.prepared = read.mark, read.rendering, edit.read
	if write.forkRendering == nil {
		write.rendered = edit.rendered
	}
	write.copied = preloadedEdit{artifactID: edit.artifactID, text: edit.text}
	return &liveStep{live: live, rendering: rendering, seq: point.seq, structs: structs, blocks: edit.blocks}, nil
}

func (s *Service) runInSteps(ctx context.Context, op *liveOperation, run func() (writtenOperation, error)) (writtenOperation, error) {
	for try := 1; ; try++ {
		made, err := run()
		if op.step == nil || err == nil {
			return made, err
		}
		var copies *needsCopy
		moved := errors.Is(err, errDocumentMoved)
		if !moved && !errors.As(err, &copies) {
			return made, err
		}
		if ledger := ledgerFrom(ctx); ledger.stepping {
			ledger.staged = stagedWrites{}
		}
		why := accesslog.EditMovedDocument
		if copies != nil {
			why = copies.why
		}
		if err := s.reopenOperation(ctx, op, moved && try < stepTries, why); err != nil {
			return writtenOperation{}, err
		}
	}
}

func (s *Service) reopenOperation(ctx context.Context, op *liveOperation, steps bool, why accesslog.EditCase) error {
	op.write.releaseFork()
	op.step, op.updates, op.panicked = nil, nil, false
	if steps {
		step, err := s.openStep(ctx, op.write)
		if err != nil {
			return err
		}
		if step != nil {
			op.step, op.read = step, op.write.forkRead
			return nil
		}
	} else {
		accesslog.EditOf(ctx).WorkedAgain(why)
	}
	fork, err := s.forkLive(ctx, op.write)
	if err != nil {
		return err
	}
	op.fork, op.read = fork, op.write.forkRead
	return nil
}

func (op *liveOperation) changeInStep(mutate func() error) (err error) {
	op.write.prepared = markedTree{}
	defer recoverMutation(op.logger, op.write.artifactID, &err, &op.panicked)
	return mutate()
}

func (s *Service) writeInStep(ctx context.Context, op *liveOperation, edit *batchWrite, current pmdoc.ValidDocument, held *pmdoc.Node) error {
	step, write := op.step, op.write
	write.clientID = crdt.NewClientID()
	client, fragment := write.clientID, step.rendering.fragment
	undone, ended := false, s.commitHooks.stepBegins(step)
	defer func() {
		if !undone {
			s.checkStepUndone(write.artifactID, step, client)
		}
		ended()
	}()
	var check *lossCheck
	update, err := step.live.Speculate(client, nil, func(txn *crdt.Transaction) error {
		if step.rendering.seq != step.seq {
			return errDocumentMoved
		}
		defer s.commitHooks.writesInStep(write.artifactID, txn)()
		var err error
		if edit.edited, err = pmdoc.UpdateEditedDocument(txn, fragment, current, edit.written.runs, edit.valid, held); err != nil {
			return err
		}
		if edit.edited.Node() == nil {
			return &needsCopy{accesslog.EditUnreadWrite}
		}
		step.vector = txn.StateVector()
		step.blocks = step.blocks.With(fragment, current.Node(), edit.edited.Node())
		op.read.noPendingDeletes = txn.PendingDeleteRanges() == 0
		write.forkRead = op.read
		check, err = insertedInStep(fragment, client, step.vector, edit.batch.writes)
		return err
	})
	undone = err == nil || errors.Is(err, errDocumentMoved)
	if err != nil {
		return err
	}
	if check != nil {
		ledgerFrom(ctx).stageLoss(write, check)
	}
	if len(update) > 0 {
		op.updates = append(op.updates, update)
	}
	return nil
}

func insertedInStep(fragment *crdt.YXmlFragment, client crdt.ClientID, vector crdt.StateVector, blocks func(map[string]struct{}) []map[string]struct{}) (*lossCheck, error) {
	inserted, err := pmdoc.AuthoredTextWithin(fragment, client, 0, vector[client])
	if err != nil {
		return nil, documentSchemaError(err)
	}
	if len(inserted) == 0 {
		return nil, nil
	}
	candidates := make(map[string]struct{}, len(inserted))
	for block := range inserted {
		candidates[block] = struct{}{}
	}
	check := newLossCheck(client, 0, blocks(candidates), inserted)
	if check != nil {
		check.holders, check.whole = check.inserted.Holders(fragment, client, 0)
	}
	return check, nil
}

func (s *Service) checkStepUndone(room string, step *liveStep, client crdt.ClientID) {
	problem := step.remains(client)
	if problem == "" {
		return
	}
	s.log().Error("dispatch: an open document is not as it was before an edit that failed; it is loaded again", "room", room, "difference", problem)
	s.failRoom(room, errStepRemains)
}

func (step *liveStep) remains(client crdt.ClientID) (problem string) {
	defer func() {
		if recover() != nil {
			problem = "it cannot be read"
		}
	}()
	before := step.rendering.position(step.live)
	structs := step.live.StructCount()
	if after := step.rendering.position(step.live); before == step.seq && after == step.seq && structs != step.structs {
		return "the number of its items"
	}
	step.live.View(func(view *crdt.ApplyView) {
		kept := step.rendering.standingTree()
		read, err := pmdoc.ReadUnshared(step.rendering.fragment)
		switch {
		case view.Clock(client) != 0:
			problem = "it holds items of the edit"
		case err != nil || len(read.Node().Children) != len(kept.nodes):
			problem = "its blocks"
		default:
			for index, node := range kept.nodes {
				if node != nil && !node.EqualWithBlockIDs(read.Node().Children[index]) {
					problem = "the text of a block"
				}
			}
		}
	})
	return problem
}

func (s *Service) lostInRoom(write *liveWrite, shared [][]byte) (lost []int, judged bool, err error) {
	live := s.residentRoomForWrite(write)
	if live == nil || parks(live) {
		return nil, false, nil
	}
	if !s.committedSince(write.artifactID, live, write.point) && len(shared) == 0 {
		return nil, true, nil
	}
	check, fragment := write.loss, s.fragmentOf(live)
	if len(shared) == 0 && check.whole {
		stands := false
		live.View(func(view *crdt.ApplyView) { stands = check.holders.StandIn(fragment, view.StateVector()) })
		if stands {
			return nil, true, nil
		}
	}
	var lossErr error
	_, err = live.Speculate(crdt.NewClientID(), slices.Concat(write.updates, shared), func(txn *crdt.Transaction) error {
		if judged = len(txn.EncodePendingAsUpdateV1()) == 0; judged {
			lost, lossErr = check.lostInFragment(fragment)
		}
		return nil
	})
	return lost, judged && err == nil, lossErr
}

func (s *Service) renderedWithoutCopy(ctx context.Context, write *liveWrite) (bool, error) {
	if write == nil || write.finished || write.fork != nil || !write.renderingStored || write.rendered.Schema != pmdoc.ServedSchema() {
		return false, nil
	}
	return true, refuseStaleContentAt(ctx, write.deletes)
}

func copyCase(edit preloadedEdit) accesslog.EditCase {
	return cmp.Or(edit.again, accesslog.EditNoOpenTree)
}
