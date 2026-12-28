package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type renderingRefusal struct {
	error
	before, after rendering
}

func (r *renderingRefusal) Unwrap() error { return r.error }

func (r rendering) withoutImageLinks(tree *pmdoc.Node) (rendering, int) {
	if tree == nil {
		return r, 0
	}
	links := pmdoc.ImageLinksOf(tree)
	return rendering{bytes: r.bytes - links.Bytes, measured: func() pmdoc.DocumentSize {
		size := r.measured()
		size.Elements -= links.Elements
		return size
	}}, links.Count
}

func (r *renderingRefusal) fitWithoutImageLinks(before, after *pmdoc.Node) (fitted renderedTree, links int, err error) {
	unlinked, links := r.after.withoutImageLinks(after)
	if links == 0 {
		return renderedTree{}, 0, r
	}
	previous, _ := r.before.withoutImageLinks(before)
	if err := weigh(previous, unlinked); err != nil {
		return renderedTree{}, 0, err
	}
	fitted.tree = pmdoc.WithoutImageLinks(after)
	fitted.markdown, fitted.offsets, fitted.layout, err = renderTreeWithLayout(fitted.tree)
	return fitted, links, err
}

func (op *liveOperation) dropImageLinks(refused *renderingRefusal, before, after renderedTree, opts liveWriteOptions) (previous, fitted renderedTree, links int, err error) {
	if fitted, links, err = refused.fitWithoutImageLinks(before.tree, after.tree); err != nil {
		return before, after, 0, err
	}
	previous = before
	if before.tree != nil {
		previous.tree = pmdoc.WithoutImageLinks(before.tree)
		if previous.markdown, err = renderTree(previous.tree); err != nil {
			return before, after, 0, err
		}
	}
	valid, err := pmdoc.ValidateDocument(fitted.tree, "Update")
	if err != nil {
		return before, after, 0, err
	}
	fragment := op.fork.GetXmlFragment(fragmentName)
	if _, err := op.change(func() error {
		return op.fork.TransactE(func(txn *crdt.Transaction) error {
			return pmdoc.UpdateDocument(txn, fragment, valid, after.tree)
		})
	}); err != nil {
		return before, after, 0, err
	}
	if answered := opts.rendered; answered != nil && answered.tree != nil {
		*answered = renderedTree{tree: pmdoc.WithoutImageLinks(answered.tree), markdown: fitted.markdown, offsets: fitted.offsets, layout: fitted.layout}
	}
	if opts.refuse != nil {
		opts.refuse.unlinked = true
	}
	return previous, fitted, links, nil
}

func (s *Service) logDroppedImageLinks(room string, links int) {
	if links > 0 {
		s.log().Warn("dispatch: a write stored its images without their links, since the document is too large with them and fits without",
			"room", room, "links", links)
	}
}
