package docs

import (
	"context"
	"errors"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// writeSearches reaches the memo of the write running in ctx (pmdoc.Spellings), through which each
// render, read-back and parse of the write that searches is made, and each parse and stamp of block
// ids, so the write makes each once and its build before its lock and its try under the lock read
// the same trees, block ids included. A write under a run (SpellingTries, a settlement's) shares
// the run's memo: before the lock a search runs within the run's place, and under the lock the
// memo's lookup-only view answers one the memo lacks, which the run records and makes before its
// next try (spellRun.search, spellMissed). A write with no run makes each search within a write
// place of its own.
type writeSearches struct {
	service *Service
	ctx     context.Context
}

func (s *Service) searchesOf(ctx context.Context) writeSearches {
	return writeSearches{service: s, ctx: ctx}
}

// search runs fn on the write's memo, with the form its searches take (writeSearches).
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

// memo is the write's memo for a parse or a stamp of block ids, neither of which searches: the
// run's, before and under its lock alike, or one of the call's own where no run holds the write.
func (w writeSearches) memo() *pmdoc.Spellings {
	if run := spellRunFrom(w.ctx); run != nil {
		return &run.memo
	}
	return &pmdoc.Spellings{}
}

// weighRendering is weighRendering of before and after, each measure made once in the write's run
// (spellRun.measure), so a seed the build before the lock weighed is not measured again under it.
func (w writeSearches) weighRendering(before, after string) error {
	return weigh(w.renderingOf(before), w.renderingOf(after))
}

// renderingOf is renderingOf(markdown), measured through the write's run where one holds it.
func (w writeSearches) renderingOf(markdown string) rendering {
	run := spellRunFrom(w.ctx)
	if run == nil {
		return renderingOf(markdown)
	}
	return rendering{bytes: len(markdown), measured: func() pmdoc.DocumentSize { return run.measure(markdown) }}
}

// stampFresh gives each block of tree that carries no id one minted through the write's memo, the
// same on each try of the write. The memo answers a tree equal to one it stamped with the same
// ids, so two equal blocks given fresh ids in one try would share them: each stamp is keyed by its
// place among the try's fresh stamps as well (spellRun.freshStamps), which the tries take in the
// same order.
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

// render is valid's rendering with its block offsets and layout (pmdoc.Spellings.Render), counted
// as every whole render of a document is (countDocumentRender).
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

// renderTree is the markdown of tree, a tree a write builds or parses, whose refusal by the
// renderer is that write's own (renderTreeError).
func (w writeSearches) renderTree(tree *pmdoc.Node) (string, error) {
	markdown, _, _, err := w.renderTreeWithLayout(tree)
	return markdown, err
}

// renderTreeWithOffsets is renderTree with each identified block's byte range in the markdown,
// which the same render records, so a write that stores the rendering indexes its blocks and cuts
// its mentions' excerpts (indexDocument) from it rather than rendering the tree again for them.
func (w writeSearches) renderTreeWithOffsets(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	markdown, offsets, _, err := w.renderTreeWithLayout(tree)
	return markdown, offsets, err
}

// renderTreeWithLayout is renderTreeWithOffsets with the rendering's pmdoc.Layout, from the same
// render: for a write that hands the operation it writes through the rendering it made of the tree
// it wrote, which a warm operation offers the room's commit note, which may keep it and splice later
// commits into the layout beside the markdown (writtenRendering, roomRendering.note).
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

// documentMarkdown renders a tree treeOf read from a document, with each identified block's byte
// range, so a tree only the renderer refuses is that document's OutsideSchemaError, as treeOf makes
// one the reader refuses.
func (w writeSearches) documentMarkdown(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	valid, err := pmdoc.ValidateDocument(tree, "Render")
	if err != nil {
		return "", nil, documentSchemaError(err)
	}
	markdown, offsets, _, err := w.documentRendering(valid)
	return markdown, offsets, err
}

// documentRendering is documentMarkdown of a tree readForkTree already validated, with the
// rendering's pmdoc.Layout from the same render.
func (w writeSearches) documentRendering(valid pmdoc.ValidDocument) (string, []pmdoc.BlockOffset, *pmdoc.Layout, error) {
	markdown, offsets, layout, err := w.render(valid)
	return markdown, offsets, layout, documentSchemaError(err)
}

// nearestLosses is each node of tree its rendering writes in its nearest spelling
// (pmdoc.Spellings.NearestLosses).
func (w writeSearches) nearestLosses(tree *pmdoc.Node) ([]pmdoc.Loss, error) {
	var losses []pmdoc.Loss
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		var err error
		losses, err = memo.NearestLosses(form, tree)
		return err
	})
	return losses, err
}

// lossyAsBaseBytes is tree written with each node no markdown spells as the release before wrote
// it (pmdoc.Spellings.LossyAsBaseBytes).
func (w writeSearches) lossyAsBaseBytes(tree *pmdoc.Node) (string, error) {
	var markdown string
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		var err error
		markdown, err = memo.LossyAsBaseBytes(form, tree)
		return err
	})
	return markdown, err
}

// refuseMisreadWrite refuses after where it reads back otherwise than before did
// (pmdoc.Spellings.RefuseMisreadWrite).
func (w writeSearches) refuseMisreadWrite(before, after *pmdoc.Node) error {
	return w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		return memo.RefuseMisreadWrite(form, before, after)
	})
}

// newMisread is what after reads back as otherwise where before did not
// (pmdoc.Spellings.NewMisread), "" for nothing.
func (w writeSearches) newMisread(before, after *pmdoc.Node) (string, error) {
	var misread string
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		var err error
		misread, err = memo.NewMisread(form, before, after)
		return err
	})
	return misread, err
}

// refuseMisreadStored judges markdown, the text a write stores as after, as an upload of it would be
// judged (pmdoc.Spellings.RefuseMisreadStored).
func (w writeSearches) refuseMisreadStored(before *pmdoc.Node, previous string, after *pmdoc.Node, markdown string) (pmdoc.StoredVerdict, error) {
	var verdict pmdoc.StoredVerdict
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		var err error
		verdict, err = memo.RefuseMisreadStored(form, before, previous, after, markdown)
		return err
	})
	return verdict, err
}

// readBackBlock is block's markdown read back once (pmdoc.Spellings.ReadBackBlock). A read-back
// the run makes before its next try, or the search's own failure, is both verdicts, as a refusal
// is.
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

// agreeWithReadBack is doc holding what its markdown reads back as where the write left a shape
// the markdown reads back unambiguously (pmdoc.Spellings.AgreeWithReadBack).
func (w writeSearches) agreeWithReadBack(before, doc *pmdoc.Node, first, last int, halves bool) (*pmdoc.Node, error) {
	var agreed *pmdoc.Node
	err := w.search(func(memo *pmdoc.Spellings, form pmdoc.Form) error {
		var err error
		agreed, err = memo.AgreeWithReadBack(form, before, doc, first, last, halves)
		return err
	})
	return agreed, err
}

// parseWritten is markdown parsed as a write over live takes it, with its rendering read back
// (pmdoc.Spellings.ParseWritten).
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

// parseWrittenAsReplacement is markdown parsed as the most permissive replacement takes it, with
// its rendering read back (pmdoc.Spellings.ParseWrittenAsReplacement).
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
