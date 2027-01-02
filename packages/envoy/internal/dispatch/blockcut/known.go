package blockcut

import (
	"crypto/sha256"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Large is the size in bytes from which a change inside a top-level block is read in a stretch of its
// own. A smaller block is always read whole.
const Large = 4 << 10

// Sum stands for the Markdown of a block that the editor's code of this build wrote. It holds the
// number of that code too, so nothing has to forget a sum: a text that something else wrote, or another
// version of the code, has another one.
func Sum(markdown string) []byte {
	text := pmdoc.TextSum(markdown)
	sum := sha256.Sum256(strconv.AppendInt(text[:], doctext.EditorWriter, 10))
	return sum[:]
}

// Sums are those of the large top-level blocks of markdown, and of those among them that the editor's
// code wrote. There are none where it wrote none of them. layout is the layout of markdown.
func Sums(markdown string, layout *pmdoc.Layout) (large, byEditor [][]byte) {
	blocks := slices.DeleteFunc(layout.Blocks(), func(block pmdoc.LaidOutBlock) bool { return block.To-block.From < Large })
	if !slices.ContainsFunc(blocks, func(block pmdoc.LaidOutBlock) bool { return block.ByEditor }) {
		return nil, nil
	}
	for _, block := range blocks {
		sum := Sum(markdown[block.From:block.To])
		large = append(large, sum)
		if block.ByEditor {
			byEditor = append(byEditor, sum)
		}
	}
	return large, byEditor
}

// Unsure says whether document has a large top-level block that is not known to be written by the
// editor's code.
func Unsure(document *pmdoc.RenderedDocument) bool {
	return slices.ContainsFunc(document.Layout.Blocks(), func(block pmdoc.LaidOutBlock) bool {
		return block.To-block.From >= Large && !block.ByEditor
	})
}

// WithKnown is document, where each large top-level block that has one of the sums is ByEditor.
func WithKnown(document *pmdoc.RenderedDocument, sums [][]byte) *pmdoc.RenderedDocument {
	if len(sums) == 0 || document.Layout == nil {
		return document
	}
	blocks, kept := document.Layout.Blocks(), make(map[string]struct{}, len(sums))
	for _, sum := range sums {
		kept[string(sum)] = struct{}{}
	}
	known := *document
	known.Layout = document.Layout.WithEditorBlocks(func(index int) bool {
		block := blocks[index]
		if block.ByEditor || block.To-block.From < Large {
			return block.ByEditor
		}
		_, found := kept[string(Sum(document.Markdown[block.From:block.To]))]
		return found
	})
	return &known
}
