// Package editorcode is the doctext.Codec of the document editor's own code. That code reads Markdown
// and writes it. The rules that a block schema states, and the words of their refusals, stay in pmdoc:
// this package checks each answer by them.
package editorcode

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Caller runs the document editor's code, as an editorengine.Engine does. Each call that starts after
// Install has returned runs under the block schema that it gave, or under a later one.
type Caller interface {
	Install(blockSchemaJSON []byte) error
	Call(ctx context.Context, request []byte) (string, error)
}

// New is the Codec that reads and writes with the editor's code in engine. schema is the block schema
// that the process serves, pmdoc.ServedSchema: each call runs under it in the engine and in pmdoc, and
// runs again where another one came between.
func New(engine Caller, schema func() pmdoc.Schema) doctext.Codec {
	return &codec{engine: engine, schema: schema}
}

type codec struct {
	engine Caller
	schema func() pmdoc.Schema

	mu        sync.Mutex
	installed pmdoc.Schema
}

func (c *codec) Writer() int { return doctext.EditorWriter }

func (c *codec) Editor() (doctext.Editor, bool) { return c, true }

func (c *codec) Edit(ctx context.Context, request []byte) ([]byte, error) {
	return underOneSchema(ctx, c, func() ([]byte, error) {
		answer, err := c.engine.Call(ctx, request)
		return []byte(answer), err
	})
}

func (c *codec) Read(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
	return underOneSchema(ctx, c, func() ([]doctext.Reading, error) {
		readings := make([]doctext.Reading, len(pieces))
		request := wireRequest{Op: "read-pieces"}
		var asked []int
		for index, piece := range pieces {
			if readings[index].Refused = checkPiece(piece); readings[index].Refused != nil {
				continue
			}
			asked = append(asked, index)
			request.Pieces = append(request.Pieces, wirePiece{
				Markdown: piece.Markdown, Source: sourceNames[piece.Source], Place: placeNames[piece.Place],
				Footnotes: piece.Footnotes, WriteBack: piece.WriteBack,
			})
		}
		answer, err := c.ask(ctx, request, len(asked), func(answer wireAnswer) int { return len(answer.Readings) })
		if err != nil {
			return nil, err
		}
		for at, index := range asked {
			if readings[index], err = answer.Readings[at].reading(pieces[index]); err != nil {
				return nil, fmt.Errorf("reading %d: %w", at, err)
			}
		}
		return readings, nil
	})
}

func checkPiece(piece doctext.Piece) error {
	if !utf8.ValidString(piece.Markdown) {
		return fmt.Errorf("%w: a piece is not UTF-8", doctext.ErrRequest)
	}
	return piece.Check()
}

func (c *codec) Write(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
	return underOneSchema(ctx, c, func() ([]doctext.Writing, error) {
		writings := make([]doctext.Writing, len(runs))
		request := wireRequest{Op: "write-runs"}
		var asked []int
		for index, run := range runs {
			wire, err := wireRunOf(run)
			if err != nil {
				writings[index].Refused = err
				continue
			}
			asked = append(asked, index)
			request.Runs = append(request.Runs, wire)
		}
		answer, err := c.ask(ctx, request, len(asked), func(answer wireAnswer) int { return len(answer.Writings) })
		if err != nil {
			return nil, err
		}
		for at, index := range asked {
			if writings[index], err = answer.Writings[at].writing(runs[index].Blocks); err != nil {
				return nil, fmt.Errorf("writing %d: %w", at, err)
			}
		}
		return writings, nil
	})
}

func wireRunOf(run doctext.Run) (wireRun, error) {
	wire := wireRun{Place: placeNames[run.Place], Footnotes: run.Footnotes}
	if err := run.Check(); err != nil {
		return wire, err
	}
	if run.Place == doctext.Whole || len(run.Blocks) > 0 {
		if err := pmdoc.ValidateBlocks(run.Blocks, run.Parent); err != nil {
			return wire, err
		}
	}
	var err error
	if wire.Blocks, err = pmdoc.EncodeBlocks(run.Blocks); err == nil && len(run.Before) > 0 {
		wire.Before, err = pmdoc.EncodeBlocks(run.Before)
	}
	return wire, err
}

func (c *codec) ask(ctx context.Context, request wireRequest, asked int, answered func(wireAnswer) int) (wireAnswer, error) {
	if asked == 0 {
		return wireAnswer{}, nil
	}
	encoded, err := encode(request)
	if err != nil {
		return wireAnswer{}, err
	}
	text, err := c.engine.Call(ctx, encoded)
	if err != nil {
		return wireAnswer{}, err
	}
	answer, err := decode(text)
	if err != nil {
		return wireAnswer{}, err
	}
	if count := answered(answer); count != asked {
		return wireAnswer{}, fmt.Errorf("%d answers came to %d questions", count, asked)
	}
	return answer, nil
}

func underOneSchema[Answer any](ctx context.Context, c *codec, work func() (Answer, error)) (Answer, error) {
	var none Answer
	for {
		schema := c.schema()
		err := c.install(schema)
		answer := none
		if err == nil {
			answer, err = work()
		}
		if ended := ctx.Err(); ended != nil && (err != nil || c.schema() != schema) {
			return none, ended
		}
		if c.schema() != schema {
			continue
		}
		if err != nil {
			return none, withoutAnswer(err)
		}
		return answer, nil
	}
}

func (c *codec) install(schema pmdoc.Schema) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.installed.Serial() >= schema.Serial() {
		return nil
	}
	if err := c.engine.Install(schema.JSON()); err != nil {
		return err
	}
	c.installed = schema
	return nil
}

func withoutAnswer(err error) error {
	for _, limit := range [...]error{editorengine.ErrCPULimit, editorengine.ErrMemoryLimit, editorengine.ErrRequestLimit} {
		if errors.Is(err, limit) {
			return fmt.Errorf("%w: %w", doctext.ErrLimit, err)
		}
	}
	return fmt.Errorf("%w: %w", doctext.ErrUnavailable, err)
}
