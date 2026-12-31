package docs

import (
	"context"
	"errors"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type renderingRefusal struct{ error }

func (r *renderingRefusal) Unwrap() error { return r.error }

func fitWithoutImageLinks(refused error, before, after renderedTree, working stillWorking) (previous, fitted renderedTree, err error) {
	var tooLarge *renderingRefusal
	if !errors.As(refused, &tooLarge) {
		return before, after, refused
	}
	fitted.tree, fitted.droppedLinks = pmdoc.WithoutImageLinks(after.tree)
	if fitted.droppedLinks == 0 {
		return before, after, refused
	}
	if err = working(); err != nil {
		return before, after, err
	}
	if fitted.markdown, fitted.offsets, fitted.layout, err = renderTreeWithLayout(fitted.tree); err != nil {
		return before, after, err
	}
	fitted.schema = fitted.layout.Schema()
	previous = before
	if before.tree != nil {
		if err = working(); err != nil {
			return before, after, err
		}
		previous.tree, _ = pmdoc.WithoutImageLinks(before.tree)
		if previous.markdown, err = renderTree(previous.tree); err != nil {
			return before, after, err
		}
	}
	return previous, fitted, weighRendering(previous.markdown, fitted.markdown)
}

func (u uploadReading) tooLarge(liveMarkdown string) bool {
	return refuseGrowth(growth{before: liveMarkdown, after: u.stored.markdown, unchanged: u.live != nil && liveMarkdown == u.stored.markdown, serverState: func() bool {
		return u.live != nil && u.stored.tree.EqualOutsideServerState(u.live)
	}}) != nil
}

func (u uploadReading) withoutImageLinksWhereTooLarge(markdown, liveMarkdown string, working stillWorking) (uploadReading, error) {
	links := pmdoc.ImageLinks(u.stored.tree)
	if links == 0 || !u.tooLarge(liveMarkdown) {
		return u, nil
	}
	if err := working(); err != nil {
		return uploadReading{}, err
	}
	live := u.live
	if live != nil {
		live, _ = pmdoc.WithoutImageLinks(live)
	}
	unlinked, err := readUpload(pmdoc.ParseWrittenWithoutImageLinks, live, markdown)
	if err != nil {
		return uploadReading{}, err
	}
	unlinked.stored.droppedLinks = links
	return unlinked, working()
}

func (op *liveOperation) dropImageLinks(ctx context.Context, s *Service, refused error, before, after renderedTree, answered *renderedTree, working stillWorking) (previous, fitted renderedTree, err error) {
	if previous, fitted, err = fitWithoutImageLinks(refused, before, after, working); err != nil {
		return before, after, err
	}
	valid, err := pmdoc.ValidateDocument(fitted.tree, "Update")
	if err != nil {
		return before, after, err
	}
	if err := working(); err != nil {
		return before, after, err
	}
	if err := op.change(ctx, s, func(txn *crdt.Transaction) error {
		if err := pmdoc.UpdateDocument(txn, txn.GetXmlFragment(fragmentName), valid, after.tree); err != nil {
			return err
		}
		fitted.state = versionStateIn(txn)
		return nil
	}); err != nil {
		return before, after, err
	}
	if answered != nil && answered.tree != nil {
		tree, links := pmdoc.WithoutImageLinks(answered.tree)
		*answered = renderedTree{tree: tree, markdown: fitted.markdown, offsets: fitted.offsets, layout: fitted.layout, schema: fitted.schema, state: fitted.state, droppedLinks: links}
	}
	return previous, fitted, nil
}

const wholeCauseImageLinks = "image links dropped"

func (s *Service) dropBatchImageLinks(ctx context.Context, op *liveOperation, write *batchWrite, refused error, made *writtenOperation) error {
	linked, err := write.batch.beforeTree.Whole()
	if err != nil {
		return err
	}
	before := renderedTree{tree: linked, markdown: write.before}
	if write.outsideSchema {
		before.tree = nil
	}
	previous, fitted, err := op.dropImageLinks(ctx, s, refused, before, made.rendered, nil, write.working)
	if err != nil {
		return err
	}
	fitted.document = pmdoc.WholeDocument(fitted.tree)
	if fitted.token, err = nodeToken(fitted.tree); err != nil {
		return err
	}
	if err := measuredEditRendering(fitted.document, fitted.markdown, fitted.layout); err != nil {
		return err
	}
	made.touched.rewrote(made.rendered.tree, fitted.tree)
	op.write.nameAsTheRoomDoes(&made.touched)
	op.touched = made.touched
	if err := s.refuseStoredStateConflict(op.write, made.touched); err != nil {
		return err
	}
	if err := write.working(); err != nil {
		return err
	}
	prior, _ := pmdoc.WithoutImageLinks(linked)
	judged := *write
	judged.batch.tree, judged.batch.beforeTree = fitted.document, pmdoc.WholeDocument(prior)
	judged.batch.after, judged.batch.sparse = fitted.token, nil
	if _, judged.valid, err = judged.batch.outcome(write.outcome.Applied); err != nil {
		return err
	}
	judged.before, judged.from, judged.written, judged.cause = previous.markdown, nil, fitted, wholeCauseImageLinks
	judged.attributes, judged.priorAttributes = fitted.tree, prior
	if err := s.judgeBatch(ctx, op.write.artifactID, &judged); err != nil {
		return err
	}
	answered := write.batch
	answered.tree, answered.after, answered.sparse = fitted.document, fitted.token, nil
	outcome, valid, err := answered.outcome(write.outcome.Applied)
	if err != nil {
		return err
	}
	outcome.UnguardedBlocks = write.outcome.UnguardedBlocks
	outcome.Written = answered.readBack(fitted.document, fitted.markdown, fitted.offsets)
	write.batch, write.valid, write.written, write.outcome, write.excused = answered, valid, fitted, outcome, judged.excused
	made.rendered, made.contentChanged = fitted, write.outsideSchema || write.before != fitted.markdown
	return nil
}

func (s *Service) logDroppedImageLinks(room string, written renderedTree) {
	if written.droppedLinks > 0 {
		s.log().Warn("dispatch: a write stored its images without their links, since the document is too large with them and fits without",
			"room", room, "links", written.droppedLinks)
	}
	s.logStagedImageLinks(room, written.stagedLinks)
}

func (s *Service) logStagedImageLinks(room string, links int) {
	if links > 0 {
		s.log().Info("dispatch: a write stored new images without their links, which this build reads and does not create yet",
			"room", room, "links", links)
	}
}
