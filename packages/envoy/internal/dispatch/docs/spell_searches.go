package docs

import (
	"context"
	"errors"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type writeSearches struct {
	service *Service
	ctx     context.Context
}

func (s *Service) searchesOf(ctx context.Context) writeSearches {
	return writeSearches{service: s, ctx: ctx}
}

func (w writeSearches) search(fn func(memo *pmdoc.Spellings, form pmdoc.Form) error) error {
	if run := spellRunFrom(w.ctx); run != nil {
		return run.search(w.ctx, fn)
	}
	place, err := w.service.places.take(w.ctx, false)
	if err != nil {
		return err
	}
	defer place.release()
	return fn(&pmdoc.Spellings{}, pmdoc.Form{}.In(place))
}

func (w writeSearches) memo() *pmdoc.Spellings {
	if run := spellRunFrom(w.ctx); run != nil {
		return &run.memo
	}
	return &pmdoc.Spellings{}
}

func (w writeSearches) weighRendering(before, after string) error {
	return weigh(w.renderingOf(before), w.renderingOf(after))
}

func (w writeSearches) renderingOf(markdown string) rendering {
	run := spellRunFrom(w.ctx)
	if run == nil {
		return renderingOf(markdown)
	}
	return rendering{bytes: len(markdown), measured: func() pmdoc.DocumentSize { return run.measure(markdown) }}
}

// The memo answers a tree equal to one it stamped with the same ids, so two equal blocks given
// fresh ids in one try would share them: each stamp is keyed by its place among the try's fresh
// stamps as well (spellRun.freshStamps), which the tries take in the same order.
func (w writeSearches) stampFresh(tree *pmdoc.Node) {
	run := spellRunFrom(w.ctx)
	if run == nil {
		pmdoc.EnsureBlockIDs(tree)
		return
	}
	run.freshStamps++
	place := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: strconv.Itoa(run.freshStamps)}}}
	run.memo.EnsureBlockIDs(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{place, tree}})
}

func (w writeSearches) render(valid pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	var markdown string
	var offsets []pmdoc.BlockOffset
	var layout *pmdoc.Layout
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		var err error
		markdown, offsets, layout, err = memo.Render(form, valid)
		return err
	})
	countDocumentRender(markdown)
	return markdown, offsets, layout, err
}

func (w writeSearches) renderTree(tree *pmdoc.Node) (string, error) {
	markdown, _, _, err := w.renderTreeWithLayout(tree)
	return markdown, err
}

func (w writeSearches) renderTreeWithOffsets(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, _, err := w.renderTreeWithLayout(tree)
	return markdown, offsets, err
}

func (w writeSearches) renderTreeWithLayout(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	valid, err := pmdoc.ValidateDocument(tree, "Render")
	if err != nil {
		return "", nil, nil, renderTreeError(err)
	}
	markdown, offsets, layout, err := w.render(valid)
	if err != nil {
		return "", nil, nil, renderTreeError(err)
	}
	return markdown, offsets, layout, nil
}

func (w writeSearches) documentMarkdown(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	valid, err := pmdoc.ValidateDocument(tree, "Render")
	if err != nil {
		return "", nil, documentSchemaError(err)
	}
	markdown, offsets, _, err := w.documentRendering(valid)
	return markdown, offsets, err
}

func (w writeSearches) documentRendering(valid pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	markdown, offsets, layout, err := w.render(valid)
	return markdown, offsets, layout, documentSchemaError(err)
}

func (w writeSearches) nearestLosses(tree *pmdoc.Node) ([]pmdoc.Loss, error) {
	var losses []pmdoc.Loss
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		var err error
		losses, err = memo.NearestLosses(form, tree)
		return err
	})
	return losses, err
}

func (w writeSearches) lossyAsBaseBytes(tree *pmdoc.Node) (string, error) {
	var markdown string
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		var err error
		markdown, err = memo.LossyAsBaseBytes(form, tree)
		return err
	})
	return markdown, err
}

func (w writeSearches) refuseMisreadWrite(before, after *pmdoc.Node) error {
	return w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		return memo.RefuseMisreadWrite(form, before, after)
	})
}

func (w writeSearches) newMisread(before, after *pmdoc.Node) (string, error) {
	var misread string
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		var err error
		misread, err = memo.NewMisread(form, before, after)
		return err
	})
	return misread, err
}

func (w writeSearches) refuseMisreadStored(before *pmdoc.Node, previous string, after *pmdoc.Node, markdown string) (pmdoc.StoredVerdict, error) {
	var verdict pmdoc.StoredVerdict
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		var err error
		verdict, err = memo.RefuseMisreadStored(form, before, previous, after, markdown)
		return err
	})
	return verdict, err
}

func (w writeSearches) readBackBlock(block *pmdoc.Node) pmdoc.BlockReadBack {
	var back pmdoc.BlockReadBack
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		back = memo.ReadBackBlock(form, block)
		var need *pmdoc.NeedsSpelling
		if errors.As(back.Read, &need) {
			return need
		}
		return nil
	})
	if err != nil {
		return pmdoc.BlockReadBack{Read: err, Shape: err}
	}
	return back
}

func (w writeSearches) agreeWithReadBack(before, doc *pmdoc.Node, first, last int, halves bool) (*pmdoc.Node, error) {
	var agreed *pmdoc.Node
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		var err error
		agreed, err = memo.AgreeWithReadBack(form, before, doc, first, last, halves)
		return err
	})
	return agreed, err
}

func (w writeSearches) parseWritten(markdown string, live *pmdoc.Node) (*pmdoc.Node, pmdoc.WrittenReadBack, error) {
	var parsed *pmdoc.Node
	var read pmdoc.WrittenReadBack
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		var err error
		parsed, read, err = memo.ParseWritten(form, markdown, live)
		return err
	})
	return parsed, read, err
}

func (w writeSearches) parseWrittenAsReplacement(markdown string) (*pmdoc.Node, pmdoc.WrittenReadBack, error) {
	var parsed *pmdoc.Node
	var read pmdoc.WrittenReadBack
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		var err error
		parsed, read, err = memo.ParseWrittenAsReplacement(form, markdown)
		return err
	})
	return parsed, read, err
}
