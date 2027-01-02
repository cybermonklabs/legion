package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type suggestionDecision struct {
	id, with string
	accept   bool
	row      func() (pmdoc.PlaceRow, error)
}

type decidedSuggestion struct {
	tree   *pmdoc.Node
	valid  pmdoc.ValidDocument
	editor *editorEdit
}

func (d suggestionDecision) apply(ctx context.Context, codec doctext.Codec, start *batchTree) (decidedSuggestion, error) {
	decide := d.acceptIn
	if !d.accept {
		decide = d.rejectIn
	}
	decided, err := decide(ctx, codec, start)
	if err != nil {
		return decidedSuggestion{}, err
	}
	decided.tree = withWrittenBlockIDs(start.node, decided.tree)
	decided.valid, err = pmdoc.ValidateDocument(decided.tree, "Update")
	return decided, err
}

func (d suggestionDecision) rejectIn(ctx context.Context, codec doctext.Codec, start *batchTree) (decidedSuggestion, error) {
	change := editorChange{EditOp: model.EditOp{Op: "reject"}}
	for _, place := range pmdoc.MarkSpans(start.node, string(MarkSuggestion), d.id) {
		span, err := editorSpanOf(start.node, place)
		if err != nil {
			return decidedSuggestion{}, err
		}
		change.At = append(change.At, span)
	}
	if err := askEditor(ctx, codec, start, []editorChange{change}); err != nil {
		return decidedSuggestion{}, err
	}
	if start.editor != nil {
		return start.editor.decided()
	}
	next, err := rejectedInsert(start.node, d.id)
	if err != nil {
		return decidedSuggestion{}, err
	}
	return decidedSuggestion{tree: pmdoc.SettleDerived(start.node, next, nil)}, nil
}

func (d suggestionDecision) acceptIn(ctx context.Context, codec doctext.Codec, start *batchTree) (decidedSuggestion, error) {
	valid, err := start.validated("the accept of a suggestion")
	if err != nil {
		return decidedSuggestion{}, err
	}
	row, err := d.row()
	if err != nil {
		return decidedSuggestion{}, err
	}
	place, found, err := pmdoc.NewPlaceFinder(valid.QuoteFinder(), []pmdoc.PlaceRow{row}).Find(row)
	switch {
	case err != nil:
		return decidedSuggestion{}, documentSchemaError(err)
	case !found:
		return decidedSuggestion{}, ErrAnchorOrphaned
	case len(place.Beside) > 0:
		return decidedSuggestion{}, &ErrInvalidOp{Field: "anchor", Reason: "other text carries the mark of the suggestion too, " +
			"and accepting it would replace only a part of that text; reject the suggestion, or make it again on the text to replace"}
	case place.Torn:
		return decidedSuggestion{}, &ErrInvalidOp{Field: "anchor", Reason: refusedUnshown + "; reject the suggestion, or make it again without it"}
	}
	decided, err := acceptedSuggestion(ctx, codec, start, place.Range, d.id, d.with)
	if err != nil {
		return decidedSuggestion{}, err
	}
	decided.tree, _ = pmdoc.KeepMarksWithin(decided.tree, map[pmdoc.MarkRef][]pmdoc.Range{{Type: string(MarkSuggestion), ID: d.id}: nil})
	return decided, nil
}

func (d suggestionDecision) unwritable(err error) error {
	if !d.accept || !errors.Is(err, pmdoc.ErrSchema) {
		return err
	}
	return &ErrInvalidOp{Field: "replace_with", Reason: fmt.Sprintf(
		"replace_with %q leaves the document holding what this Dispatch build cannot write (%v); reject the suggestion", d.with, err,
	)}
}

func acceptedSuggestion(ctx context.Context, codec doctext.Codec, start *batchTree, match pmdoc.Range, id, with string) (decidedSuggestion, error) {
	valid, err := start.validated("the accept of a suggestion")
	if err != nil {
		return decidedSuggestion{}, err
	}
	span, err := editorSpanOf(start.node, match)
	if err != nil {
		return decidedSuggestion{}, err
	}
	change := editorChange{EditOp: model.EditOp{Op: "accept", With: with}, At: []editorSpan{span}, Mark: id}
	if err := askEditor(ctx, codec, start, []editorChange{change}); err != nil {
		return decidedSuggestion{}, err
	}
	if edit := start.editor; edit != nil {
		for _, step := range edit.steps {
			if err := refuseBrokenAsks(start.node, step.valid.Node()); err != nil {
				return decidedSuggestion{}, err
			}
		}
		return edit.decided()
	}
	next, err := acceptedSuggestionTree(valid, match, id, with)
	if err != nil {
		return decidedSuggestion{}, err
	}
	return decidedSuggestion{tree: pmdoc.SettleDerived(start.node, next, nil)}, nil
}

func (e *editorEdit) decided() (decidedSuggestion, error) {
	if e.refused != nil {
		return decidedSuggestion{}, e.refused.err
	}
	return decidedSuggestion{tree: e.settled, editor: e}, nil
}

func (d decidedSuggestion) rendered(ctx context.Context) (renderedTree, error) {
	if d.editor == nil {
		return renderedTree{}, nil
	}
	rendered, err := d.editor.rendered(ctx)
	if err != nil {
		return renderedTree{}, err
	}
	return renderedTree{tree: d.tree, markdown: rendered.Markdown, offsets: rendered.Offsets, layout: rendered.Layout}, nil
}

func editorSpanOf(tree *pmdoc.Node, r pmdoc.Range) (editorSpan, error) {
	from, err := editorPlaceOf(tree, r.From)
	if err != nil {
		return editorSpan{}, err
	}
	to, err := editorPlaceOf(tree, r.To)
	return editorSpan{From: from, To: to}, err
}

func editorPlaceOf(tree *pmdoc.Node, position int) (editorPlace, error) {
	at, found := pmdoc.ContainingTextblock(tree, position)
	if !found {
		return editorPlace{}, fmt.Errorf("no text block holds the place %d of a suggestion", position)
	}
	place := editorPlace{Offset: position - at.Content.From + 1}
	inside := at.Node
	for _, holder := range at.Ancestors {
		place.Block = append(place.Block, slices.Index(holder.Children, inside))
		inside = holder
	}
	slices.Reverse(place.Block)
	return place, nil
}
