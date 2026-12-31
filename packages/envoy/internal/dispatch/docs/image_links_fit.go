package docs

import (
	"errors"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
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

func (op *liveOperation) dropImageLinks(refused error, before, after renderedTree, answered *renderedTree, working stillWorking) (previous, fitted renderedTree, err error) {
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
	fragment := op.fork.GetXmlFragment(fragmentName)
	if _, err := op.change(func() error {
		return op.fork.TransactE(func(txn *crdt.Transaction) error {
			return pmdoc.UpdateDocument(txn, fragment, valid, after.tree)
		})
	}); err != nil {
		return before, after, err
	}
	if answered != nil && answered.tree != nil {
		tree, links := pmdoc.WithoutImageLinks(answered.tree)
		*answered = renderedTree{tree: tree, markdown: fitted.markdown, offsets: fitted.offsets, layout: fitted.layout, droppedLinks: links}
	}
	return previous, fitted, nil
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
