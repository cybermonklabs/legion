package pmdoc

import (
	"fmt"
)

// maxTablePaddingCells is how many empty cells the tables in the markdown one caller write sends
// - a document, the operations of an edit batch, an accepted suggestion - may have added to their
// short rows, and an accept or a reject to the rows of the tables its splice cut (PadTables).
const maxTablePaddingCells = 10_000

var ErrTablePadding = fmt.Errorf("%w: table padding", ErrSchema)

type tablePadding struct {
	written int
	implied int
}

func (p tablePadding) cells() int {
	return p.implied - p.written
}

// WriteBudget is what one caller write's markdown may cost: the elements it makes (elementCount),
// and the empty cells reading or padding its tables may add to their short rows. A caller write
// takes one (NewWriteBudget) and spends it on every parse of the markdown it sends and every table
// it pads, so the elements and cells it costs are bounded however many operations carry them.
// Reading back a rendering spends a budget of its own (readBackBudget), which counts no elements.
type WriteBudget struct {
	cells    int
	tables   int
	limit    int
	scope    string
	elements elementCount
}

func NewWriteBudget() *WriteBudget {
	return &WriteBudget{limit: maxTablePaddingCells, scope: "this write", elements: newElementCount(MaxDocumentElements)}
}

// readBackBudget is the budget of one parse of a rendering. The renderer writes a row short
// where its table's spans are left unwritten (renderSpanless) or past the cells its spans may add
// (maxSpanCells), or where the tree holds a short row, so the cells its parse pads are the tree's
// own, not a caller's: a table the browser editor pads whose spans the renderer writes whole pads
// at most maxSpanCells cells in any read-back. A rendering's elements are its tree's, so they are
// not counted.
func readBackBudget() *WriteBudget {
	return &WriteBudget{limit: maxSpanCells, scope: "this read-back", elements: newElementCount(0)}
}

// quoteBudget is the budget of a quote read as markdown (renderedMarkdownQuote), which matches by
// text: the cells a short row is padded with hold none, so a quote pads none. A quote is a caller's
// markdown as much as a write's is - the `find` of an edit, the quote of a comment or an ask - so
// it makes at most MaxDocumentElements elements; past them it is no markdown at all, and the lookup
// matches it by its text alone.
func quoteBudget() *WriteBudget {
	return &WriteBudget{limit: 0, scope: "a quote", elements: newElementCount(MaxDocumentElements)}
}

func (b *WriteBudget) add(padding tablePadding) error {
	b.tables++
	b.cells += padding.cells()
	if b.cells <= b.limit {
		return nil
	}
	return fmt.Errorf(
		"%w: table %d writes %d cells, which padding its rows to the table's width would make %d, adding %d; tables in %s would add %d cells (limit %d)",
		ErrTablePadding, b.tables, padding.written, padding.implied, padding.cells(), b.scope, b.cells, b.limit,
	)
}

type wideRow struct {
	cells, width int
	opening      string
	firstBlock   bool
}

func (row wideRow) Error() string {
	return fmt.Sprintf("a table row holding %d cells where its table has %d, written \"%s\": a cell ends at every | not written \\|, in code and links too, and at a | after an even run of backslashes (\\\\|), and the engine keeps cells past the table's width, but the document service requires every row to fit its header; write a | inside a cell as \\|, or give the header and delimiter rows as many cells as the row", row.cells, row.width, row.opening)
}
