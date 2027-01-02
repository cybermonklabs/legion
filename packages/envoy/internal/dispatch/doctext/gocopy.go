package doctext

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

type goCopy struct{}

const pastFirstByte = "\n"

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

func (goCopy) Places(ctx context.Context, pieces []Piece) ([]Places, error) {
	for _, piece := range pieces {
		if err := piece.Check(); err != nil {
			return nil, err
		}
	}
	return answers(ctx, pieces, placesIn)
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
		written := writeRun(Run{Blocks: pmdoc.UnderPaths(read.Blocks), Place: piece.Place, Parent: piece.Parent, Footnotes: piece.Footnotes})
		reading.Written = &written
	}
	return reading
}

func placesIn(piece Piece) Places {
	body := piece.Markdown
	if piece.Place == Inside {
		body = pastFirstByte + body
	}
	places := Places{Code: text.CodeRanges(body), Links: mentions.LinkRanges(body)}
	if strings.Contains(body, ":::") {
		places.Questions = pmdoc.QuestionBlocks(body)
		places.Answers = pmdoc.AnswerAttributeSpans(body)
		places.Decision, _ = pmdoc.FindDecisionCard(body)
	}
	before := len(body) - len(piece.Markdown)
	for index := range places.Code {
		places.Code[index].Start -= before
		places.Code[index].End -= before
	}
	for index := range places.Links {
		places.Links[index].Open -= before
		places.Links[index].Words -= before
		places.Links[index].Close -= before
	}
	for index := range places.Answers {
		places.Answers[index].Start -= before
		places.Answers[index].End -= before
	}
	return places
}

func writeRun(run Run) Writing {
	if err := run.Check(); err != nil {
		return Writing{Refused: err}
	}
	written := pmdoc.WritePiece(run.Blocks, run.Before, formOf(run.Place, run.Parent, run.Footnotes))
	return Writing{
		Markdown: written.Markdown, Starts: written.Starts, Offsets: written.Offsets, Same: written.Same, Refused: written.Refused,
		Counts: Counts{Elements: written.Elements, Nodes: written.Nodes, Cells: written.Cells},
	}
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
