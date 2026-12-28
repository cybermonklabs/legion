package docs

import (
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var errJoinsTwoTables = errors.New("the insert runs from one table into the next, and removing it would join the two tables")

func rejectedInsert(schema pmdoc.SchemaContext, tree *pmdoc.Node, id string) (*pmdoc.Node, error) {
	budget := pmdoc.NewWriteBudget()
	spans := pmdoc.MarkSpans(tree, string(MarkSuggestion), id)
	nothing := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph"}}}
	next := tree
	for index := len(spans) - 1; index >= 0; index-- {
		span := spans[index]
		first, _ := pmdoc.ContainingTextblock(next, span.From)
		last, _ := pmdoc.ContainingTextblock(next, span.To)
		if joinsTwo(first, last, "table") {
			return nil, rejectSpliceRefusal(errJoinsTwoTables)
		}
		valid, err := schema.ValidateDocument(next, "Splice")
		if err != nil {
			return nil, rejectSpliceRefusal(err)
		}
		spliced, cut, err := valid.SpliceCut(span, nothing)
		if err != nil {
			return nil, rejectSpliceRefusal(err)
		}
		found, err := matchedBlocks(valid, len(next.Children), span)
		if err != nil {
			return nil, rejectSpliceRefusal(err)
		}
		if next, err = padCutTables(spliced, found, cut, budget); err != nil {
			return nil, rejectSpliceRefusal(err)
		}
		if err := schema.Validate(next); err != nil {
			return nil, rejectSpliceRefusal(err)
		}
	}
	if _, err := schema.Render(next); err != nil {
		return nil, rejectSpliceRefusal(err)
	}
	return next, nil
}

func joinsTwo(from, to pmdoc.TextblockAt, nodeType string) bool {
	holder := func(at pmdoc.TextblockAt) *pmdoc.Node {
		for _, ancestor := range at.Ancestors {
			if ancestor.Type == nodeType {
				return ancestor
			}
		}
		return nil
	}
	first, last := holder(from), holder(to)
	return first != nil && last != nil && first != last
}

func rejectSpliceRefusal(err error) error {
	const advice = "accept the suggestion, or remove the text by editing the document"
	switch {
	case errors.Is(err, pmdoc.ErrJoinEmptiesTypedBlock):
		return &ErrInvalidOp{Field: "anchor", Reason: "the insert runs into an ask or callout from the text before it, and " +
			"removing it would join the two and leave the ask or callout empty; " + advice}
	case errors.Is(err, errJoinsTwoTables):
		return &ErrInvalidOp{Field: "anchor", Reason: err.Error() + "; " + advice}
	case errors.Is(err, pmdoc.ErrSchema):
		return &ErrInvalidOp{Field: "anchor", Reason: fmt.Sprintf("removing the insert would leave a shape the document "+
			"cannot hold (%v); %s", err, advice)}
	}
	return err
}
