package docs

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func sparseDocumentReading(t *testing.T, doc *pmdoc.Node, read ...int) *pmdoc.SparseDocument {
	t.Helper()
	bounds := make([]pmdoc.Range, 0, len(doc.Children))
	position := 0
	for _, block := range doc.Children {
		size := pmdoc.Size(block)
		bounds = append(bounds, pmdoc.Range{From: position, To: position + size})
		position += size
	}
	sparse, err := pmdoc.NewSparseDocument(bounds)
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range read {
		if err := sparse.Fill(index, doc.Children[index]); err != nil {
			t.Fatal(err)
		}
	}
	return sparse
}

func TestAReplacementVerdictReadsOnlyTheMatchedBlocksAndRefusesOneUnread(t *testing.T) {
	t.Parallel()
	before, err := pmdoc.Parse("Intro.\n\nBody.\n\nTail.\n")
	if err != nil {
		t.Fatal(err)
	}
	after, err := pmdoc.Parse("Intro.\n\nChanged.\n\nTail.\n")
	if err != nil {
		t.Fatal(err)
	}
	valid, err := pmdoc.ValidateDocument(before, "BlockIndexes")
	if err != nil {
		t.Fatal(err)
	}
	found, err := matchedBlocks(valid.Sparse(), pmdoc.Range{From: 9, To: 14})
	if err != nil {
		t.Fatal(err)
	}
	misread := fmt.Errorf("%w: the block reads back otherwise", pmdoc.ErrSchema)
	check := func(block *pmdoc.Node) error {
		if block.Equal(after.Children[1]) {
			return misread
		}
		return nil
	}
	wantBlock, wantBroke, wantErr := replacementBroke(pmdoc.WholeDocument(before), pmdoc.WholeDocument(after), found, check)
	if wantBlock != 1 || !errors.Is(wantBroke, misread) || wantErr != nil {
		t.Fatalf("the whole verdict is (%d, %v, %v), want block 1 misread", wantBlock, wantBroke, wantErr)
	}
	block, broke, err := replacementBroke(sparseDocumentReading(t, before, 1), sparseDocumentReading(t, after, 1), found, check)
	if block != wantBlock || !errors.Is(broke, misread) || err != nil {
		t.Fatalf("the verdict reading only the matched block is (%d, %v, %v), want the whole verdict (%d, %v, %v)", block, broke, err, wantBlock, wantBroke, wantErr)
	}
	for _, test := range []struct {
		name          string
		before, after *pmdoc.SparseDocument
	}{
		{"the matched block unread before the write", sparseDocumentReading(t, before, 0, 2), pmdoc.WholeDocument(after)},
		{"the written block unread after the write", pmdoc.WholeDocument(before), sparseDocumentReading(t, after, 0, 2)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			block, broke, err := replacementBroke(test.before, test.after, found, func(*pmdoc.Node) error { return nil })
			if block != -1 || broke != nil || !errors.Is(err, pmdoc.ErrStandIn) || errors.Is(err, pmdoc.ErrSchema) {
				t.Fatalf("replacementBroke = (%d, %v, %v), want an ErrStandIn error and no verdict", block, broke, err)
			}
		})
	}
}
