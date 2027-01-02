package doctext

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Go is the Go copy.
func Go() Codec { return goCopy{} }

type goCopy struct{}

func (goCopy) Writer() int { return 0 }

func (goCopy) Editor() (Editor, bool) { return nil, false }

func (c goCopy) Read(ctx context.Context, pieces []Piece) ([]Reading, error) {
	readings := make([]Reading, len(pieces))
	for index, piece := range pieces {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		readings[index] = c.read(piece)
	}
	return readings, nil
}

func (c goCopy) Write(ctx context.Context, runs []Run) ([]Writing, error) {
	writings := make([]Writing, len(runs))
	for index, run := range runs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		writings[index] = c.write(run)
	}
	return writings, nil
}

func (c goCopy) read(piece Piece) Reading {
	if piece.Source == 0 || piece.Place == 0 {
		return Reading{Refused: ErrUnplaced}
	}
	tree, err := parse(piece)
	if err != nil {
		return Reading{Refused: err}
	}
	reading := Reading{Blocks: tree.Children}
	if err := pmdoc.AskWrittenContentError(tree); err != nil {
		reading.Broken = []BrokenBlock{{Type: "ask", Broke: err.Error()}}
	}
	if !piece.WriteBack {
		return reading
	}
	written := c.write(Run{Blocks: tree.Children, Place: piece.Place, Parent: piece.Parent, Footnotes: piece.Footnotes})
	if written.Refused == nil {
		back := piece
		back.Markdown, back.Source = written.Markdown, Stored
		again, err := parse(back)
		written.Same = err == nil && sameBlocks(again.Children, tree.Children)
	}
	if written.Refused == nil && !written.Same {
		written.Refused = pmdoc.ErrMisreadRendering
	}
	if written.Refused != nil {
		return Reading{Refused: written.Refused}
	}
	reading.Written = &written
	return reading
}

func parse(piece Piece) (*pmdoc.Node, error) {
	budget := pmdoc.NewWriteBudget()
	if piece.Parent != "" {
		return pmdoc.ParseFragmentIntoReferring(piece.Markdown, piece.Parent, piece.Footnotes, budget, nil)
	}
	return pmdoc.ParseFragmentReferring(piece.Markdown, piece.Place != Inside, piece.Footnotes, budget, nil)
}

func sameBlocks(a, b []*pmdoc.Node) bool {
	return slices.EqualFunc(a, b, func(a, b *pmdoc.Node) bool { return a.Equal(b) })
}

func (goCopy) write(run Run) Writing {
	if run.Place == 0 {
		return Writing{Refused: ErrUnplaced}
	}
	document := &pmdoc.Node{Type: "doc"}
	lead := ""
	if run.Place == Inside {
		lead = "z\n\n"
		document.Children = append(document.Children, letter())
	}
	document.Children = append(document.Children, run.Blocks...)
	for _, label := range run.Footnotes {
		defined, err := pmdoc.Parse(strings.TrimLeft(pmdoc.WithStandInDefinitions("", []string{label}), "\n"))
		if err != nil {
			return Writing{Refused: err}
		}
		document.Children = append(document.Children, defined.Children...)
	}
	text, offsets, err := pmdoc.RenderWithBlockOffsets(document)
	if err != nil {
		return Writing{Refused: err}
	}
	out := Writing{}
	end := len(lead)
	at := 0
	for _, block := range run.Blocks {
		for at < len(offsets) && offsets[at].ID != block.ID() {
			at++
		}
		if at == len(offsets) {
			return Writing{Refused: pmdoc.ErrMisreadRendering}
		}
		out.Starts = append(out.Starts, offsets[at].From-len(lead))
		end = offsets[at].To
	}
	out.Markdown = text[len(lead):end]
	return out
}

func letter() *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "z"}}}
}
