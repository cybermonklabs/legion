package doctext

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type goCopy struct{}

// Go is the server's Go code.
func Go() Codec { return goCopy{} }

func (goCopy) Writer() int { return pmdoc.RendererVersion }

func (goCopy) Editor() (Editor, bool) { return nil, false }

func (goCopy) Read(ctx context.Context, pieces []Piece) ([]Reading, error) {
	return answers(ctx, pieces, readPiece)
}

func (goCopy) Write(ctx context.Context, runs []Run) ([]Writing, error) {
	return answers(ctx, runs, writeRun)
}

func answers[Question, Answer any](ctx context.Context, questions []Question, answer func(Question) Answer) ([]Answer, error) {
	given := make([]Answer, len(questions))
	for index, question := range questions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		given[index] = answer(question)
	}
	return given, nil
}

func readPiece(piece Piece) Reading {
	if err := piece.Check(); err != nil {
		return Reading{Refused: err}
	}
	form := formOf(piece.Place, piece.Parent, piece.Footnotes)
	form.Stored = piece.Source == Stored
	read := pmdoc.ReadPiece(piece.Markdown, form)
	reading := Reading{
		Blocks: read.Blocks, Starts: read.Starts, Open: read.Open, Links: read.Links, Refused: read.Refused,
		Counts: Counts{Elements: read.Elements, Nodes: read.Nodes, Cells: read.Cells}, Source: read.Source,
	}
	for _, block := range read.Broken {
		reading.Broken = append(reading.Broken, BrokenBlock(block))
	}
	if piece.WriteBack && read.Refused == nil && !lacksTypedID(read.Blocks) {
		written := writeRun(Run{Blocks: read.Blocks, Place: piece.Place, Parent: piece.Parent, Footnotes: piece.Footnotes})
		reading.Written = &written
	}
	return reading
}

func writeRun(run Run) Writing {
	if err := run.Check(); err != nil {
		return Writing{Refused: err}
	}
	form := formOf(run.Place, run.Parent, run.Footnotes)
	written := pmdoc.WritePiece(run.Blocks, run.Before, form)
	writing := Writing{Markdown: written.Markdown, Starts: written.Starts, Offsets: written.Offsets, Same: written.Same, Refused: written.Refused}
	if writing.Same {
		form.Stored = true
		read := pmdoc.ReadPiece(writing.Markdown, form)
		writing.Counts = Counts{Elements: read.Elements, Nodes: read.Nodes, Cells: read.Cells}
	}
	return writing
}

func formOf(place Place, parent string, footnotes []string) pmdoc.PieceForm {
	return pmdoc.PieceForm{Whole: place == Whole, Opens: place == Opening, Parent: parent, Footnotes: footnotes}
}

func lacksTypedID(blocks []*pmdoc.Node) bool {
	lacks := false
	for _, block := range blocks {
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			lacks = lacks || pmdoc.IsTypedBlock(node.Type) && node.ID() == ""
			return !lacks
		})
	}
	return lacks
}
