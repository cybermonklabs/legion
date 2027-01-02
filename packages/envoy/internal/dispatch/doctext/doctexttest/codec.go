// Package doctexttest holds the stand-ins for a doctext.Codec that tests use. They stand for the
// document editor's own code where a test shows what a second Codec changes.
package doctexttest

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
)

// Codec answers with the functions that a test sets. Each that it leaves nil is the server's Go code.
// WriterNumber is its Writer, and 0 the Go code's. EditFunc is its Editor, which a nil one has not.
type Codec struct {
	WriterNumber int
	ReadFunc     func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error)
	WriteFunc    func(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error)
	PlacesFunc   func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error)
	EditFunc     func(ctx context.Context, request []byte) ([]byte, error)
}

var _ doctext.Codec = Codec{}

// Writer is WriterNumber, or the Go code's where that is 0.
func (c Codec) Writer() int {
	if c.WriterNumber == 0 {
		return doctext.Go().Writer()
	}
	return c.WriterNumber
}

func (c Codec) Read(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
	if c.ReadFunc == nil {
		return doctext.Go().Read(ctx, pieces)
	}
	return c.ReadFunc(ctx, pieces)
}

func (c Codec) Write(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
	if c.WriteFunc == nil {
		return doctext.Go().Write(ctx, runs)
	}
	return c.WriteFunc(ctx, runs)
}

// Places calls PlacesFunc.
func (c Codec) Places(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
	if c.PlacesFunc == nil {
		return doctext.Go().Places(ctx, pieces)
	}
	return c.PlacesFunc(ctx, pieces)
}

// Editor is an Editor that calls EditFunc, or none.
func (c Codec) Editor() (doctext.Editor, bool) {
	if c.EditFunc == nil {
		return nil, false
	}
	return editor(c.EditFunc), true
}

type editor func(ctx context.Context, request []byte) ([]byte, error)

func (e editor) Edit(ctx context.Context, request []byte) ([]byte, error) { return e(ctx, request) }

// Renumbered is the Go code under another Writer: its text is the same, and only the number of who
// wrote it differs.
func Renumbered(writer int) Codec { return Codec{WriterNumber: writer} }

// Failing gives no answer: each method ends in err.
func Failing(err error) Codec {
	return Codec{
		WriterNumber: doctext.EditorWriter,
		ReadFunc:     func(context.Context, []doctext.Piece) ([]doctext.Reading, error) { return nil, err },
		WriteFunc:    func(context.Context, []doctext.Run) ([]doctext.Writing, error) { return nil, err },
		PlacesFunc:   func(context.Context, []doctext.Piece) ([]doctext.Places, error) { return nil, err },
		EditFunc:     func(context.Context, []byte) ([]byte, error) { return nil, err },
	}
}

// Respelled writes as the document editor does in one respect: a word in bare brackets in a
// paragraph, which the Go code writes as [x], it writes as \[x]. A paragraph with code, HTML or a link
// keeps its spelling. It reads both spellings, and its Writer is the editor's.
func Respelled() Codec {
	return Codec{
		WriterNumber: doctext.EditorWriter,
		ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
			readings, err := doctext.Go().Read(ctx, pieces)
			for index := range readings {
				if written := readings[index].Written; written != nil {
					piece := pieces[index]
					err = errors.Join(err, respell(ctx, written, doctext.Run{
						Blocks: readings[index].Blocks, Place: piece.Place, Parent: piece.Parent, Footnotes: piece.Footnotes,
					}))
				}
			}
			return readings, err
		},
		WriteFunc: func(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
			writings, err := doctext.Go().Write(ctx, runs)
			for index := range writings {
				err = errors.Join(err, respell(ctx, &writings[index], runs[index]))
			}
			return writings, err
		},
	}
}

var bareBracket = regexp.MustCompile(`(?:^|[\s(])(\[[\w -]+\])(?:[\s.,;)]|$)`)

func respell(ctx context.Context, writing *doctext.Writing, run doctext.Run) error {
	var at []int
	for index, start := range writing.Starts {
		if run.Blocks[index].Type != "paragraph" {
			continue
		}
		end := len(writing.Markdown)
		if index+1 < len(writing.Starts) {
			end = writing.Starts[index+1]
		}
		text := writing.Markdown[start:end]
		if strings.ContainsAny(text, "`<") || strings.Contains(text, "](") {
			continue
		}
		for _, found := range bareBracket.FindAllStringSubmatchIndex(text, -1) {
			at = append(at, start+found[2])
		}
	}
	if len(at) == 0 {
		return nil
	}
	var out strings.Builder
	from := 0
	for _, bracket := range at {
		out.WriteString(writing.Markdown[from:bracket])
		out.WriteByte('\\')
		from = bracket
	}
	out.WriteString(writing.Markdown[from:])
	writing.Markdown = out.String()
	moved := func(offset int) int {
		before, _ := slices.BinarySearch(at, offset)
		return offset + before
	}
	for index, start := range writing.Starts {
		writing.Starts[index] = moved(start)
	}
	for index, offset := range writing.Offsets {
		writing.Offsets[index].From, writing.Offsets[index].To = moved(offset.From), moved(offset.To)
	}
	back, err := doctext.Go().Read(ctx, []doctext.Piece{{
		Markdown: writing.Markdown, Source: doctext.Stored, Place: run.Place, Parent: run.Parent, Footnotes: run.Footnotes,
	}})
	if err != nil {
		return err
	}
	writing.Counts = back[0].Counts
	return nil
}
