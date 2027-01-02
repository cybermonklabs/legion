package docs

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ErrDecisionReadRequired refuses a decision held by WithDecisionRead that names nothing of what its caller read.
var ErrDecisionReadRequired = errors.New("the decision must name what its caller read of the document")

type decisionReadKey struct{}

// WithDecisionRead holds a decision on a suggestion to what its caller read of the document. It is compared with the text
// that the decision is written to, for an accept and for the reject of an insertion. Every other reject leaves the text as
// it is, so it needs no read and compares none.
func WithDecisionRead(ctx context.Context, read *model.EditPrecondition) context.Context {
	return context.WithValue(ctx, decisionReadKey{}, read)
}

func checkDecisionRead(ctx context.Context, valid pmdoc.ValidDocument, suggestion pmdoc.MarkRef) error {
	read, held := ctx.Value(decisionReadKey{}).(*model.EditPrecondition)
	switch {
	case !held:
		return nil
	case read == nil:
		return ErrDecisionReadRequired
	}
	if err := checkEditPrecondition(valid.Node(), *read); err != nil || read.Document != "" {
		return err
	}
	return requireSuggestionCoverage(valid, pmdoc.MarkSpans(valid.Node(), suggestion.Type, suggestion.ID), *read)
}

func requireSuggestionCoverage(valid pmdoc.ValidDocument, spans []pmdoc.Range, read model.EditPrecondition) error {
	if len(spans) == 0 {
		return nil
	}
	indexes := make(map[int]struct{}, len(spans))
	for _, span := range spans {
		first, last, err := valid.BlockIndexes(span)
		if err != nil {
			return err
		}
		for index := first; index <= last; index++ {
			indexes[index] = struct{}{}
		}
	}
	covered := guardedBlocks(read)
	if len(indexes) == 1 {
		inner := valid.BlockIDForRange(pmdoc.Range{From: spans[0].From, To: spans[len(spans)-1].To})
		if _, named := covered[inner]; named && inner != "" {
			return nil
		}
	}
	required := make(map[string]struct{}, len(indexes))
	for index := range indexes {
		id := valid.Node().Children[index].ID()
		if id == "" {
			return &ErrInvalidPrecondition{Reason: "the suggestion stands in a block that has no id, which blocks cannot name: name the document's token"}
		}
		required[id] = struct{}{}
	}
	return refuseUnnamedBlocks(required, covered)
}
