package compare_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type caller interface {
	Call(ctx context.Context, request []byte) (string, error)
}

type wireEditor struct {
	caller
	ownPolicy map[string]int
}

func (wireEditor) Writer() int { return doctext.EditorWriter }

func (wireEditor) Editor() (doctext.Editor, bool) { return nil, false }

type wireError struct {
	kind   error
	reason string
}

func (e wireError) Error() string { return e.reason }

func (e wireError) Unwrap() error { return e.kind }

func (e wireEditor) ask(ctx context.Context, request, answer any) error {
	encoded, err := json.Marshal(request)
	if err != nil {
		return err
	}
	answered, err := e.Call(ctx, encoded)
	if err != nil {
		return err
	}
	failed := struct {
		Error *struct{ Message, Stack string }
	}{}
	if err := json.Unmarshal([]byte(answered), &failed); err == nil && failed.Error != nil {
		return fmt.Errorf("%w: %s %s", doctext.ErrUnavailable, failed.Error.Message, failed.Error.Stack)
	}
	return json.Unmarshal([]byte(answered), answer)
}

var (
	placeNames  = map[doctext.Place]string{doctext.Whole: "whole", doctext.Opening: "opening", doctext.Inside: "inside"}
	sourceNames = map[doctext.Source]string{doctext.Sent: "sent", doctext.Stored: "stored"}
	kindErrors  = map[string]error{
		"html": pmdoc.ErrBlockHTML, "schema": pmdoc.ErrSchema, "elements": pmdoc.ErrTooManyElements,
		"cells": pmdoc.ErrTooManyElements, "row": pmdoc.ErrSchema, "typed": pmdoc.ErrSchema,
	}
	goPolicy = []error{pmdoc.ErrAttributeValue, pmdoc.ErrUnknownElement, pmdoc.ErrBlockPointer}
)

type wirePiece struct {
	Markdown  string   `json:"markdown"`
	Source    string   `json:"source"`
	Place     string   `json:"place"`
	Footnotes []string `json:"footnotes,omitempty"`
	WriteBack bool     `json:"writeBack,omitempty"`
}

type wireRefusal struct{ Kind, Reason string }

func wirePieces(pieces []doctext.Piece) []wirePiece {
	out := make([]wirePiece, len(pieces))
	for index, piece := range pieces {
		out[index] = wirePiece{piece.Markdown, sourceNames[piece.Source], placeNames[piece.Place], piece.Footnotes, piece.WriteBack}
	}
	return out
}

func (e wireEditor) Read(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
	var answer struct {
		Readings []struct {
			Kind    string
			Blocks  json.RawMessage
			Starts  []int
			Links   bool
			Counts  doctext.Counts
			Refused *wireRefusal
			Source  []struct {
				Path, Type string
				ID         *string
				From, To   int
				Attributes map[string]string
			}
			Broken []struct {
				Type        string
				ID          *string
				Line        int
				Rule, Broke string
			}
		}
	}
	if err := e.ask(ctx, map[string]any{"op": "read-pieces", "pieces": wirePieces(pieces)}, &answer); err != nil {
		return nil, err
	}
	server, err := doctext.Go().Read(ctx, pieces)
	if err != nil || len(answer.Readings) != len(pieces) {
		return nil, fmt.Errorf("%w: %d readings of %d pieces, %v", doctext.ErrUnavailable, len(answer.Readings), len(pieces), err)
	}
	out := make([]doctext.Reading, len(pieces))
	for index, got := range answer.Readings {
		read := doctext.Reading{Starts: got.Starts, Open: got.Kind == "open", Links: got.Links, Counts: got.Counts}
		if read.Blocks, err = pmdoc.DecodeBlocks(got.Blocks); err != nil {
			return nil, err
		}
		for _, block := range got.Source {
			held := pmdoc.SourceBlock{Path: block.Path, Type: block.Type, From: block.From, To: block.To}
			if block.ID != nil {
				held.SavedID = *block.ID
			}
			if block.Attributes != nil {
				held.Typed = &pmdoc.TypedSource{From: block.From, To: block.To}
				for name, value := range block.Attributes {
					held.Typed.Attributes = append(held.Typed.Attributes, blockwire.BlockAttributeValue{Name: name, Value: value})
				}
				slices.SortFunc(held.Typed.Attributes, func(a, b blockwire.BlockAttributeValue) int { return cmp.Compare(a.Name, b.Name) })
			}
			read.Source = append(read.Source, held)
		}
		for _, broken := range got.Broken {
			held := doctext.BrokenBlock{Type: broken.Type, Line: broken.Line, Rule: broken.Rule, Broke: broken.Broke}
			if broken.ID != nil {
				held.ID = *broken.ID
			}
			read.Broken = append(read.Broken, held)
		}
		read.Refused = e.refusal(got.Refused, server[index].Refused)
		out[index] = read
	}
	return out, nil
}

func (e wireEditor) refusal(got *wireRefusal, server error) error {
	stays := slices.ContainsFunc(goPolicy, func(kind error) bool { return errors.Is(server, kind) })
	switch {
	case got == nil && stays:
		e.ownPolicy["a refusal that stays in Go"]++
		return server
	case got == nil:
		return nil
	case server != nil && (stays && got.Kind == "typed" || errors.Is(server, kindErrors[got.Kind])):
		if server.Error() != got.Reason {
			e.ownPolicy["a refusal of the same kind in other words"]++
		}
		return server
	}
	return wireError{kindErrors[got.Kind], got.Kind + ": " + got.Reason}
}

func (e wireEditor) Write(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
	type run struct {
		Blocks    json.RawMessage `json:"blocks"`
		Before    json.RawMessage `json:"before,omitempty"`
		Place     string          `json:"place"`
		Footnotes []string        `json:"footnotes,omitempty"`
	}
	var given []run
	for _, one := range runs {
		blocks, err := pmdoc.EncodeBlocks(one.Blocks)
		if err != nil {
			return nil, err
		}
		wire := run{Blocks: blocks, Place: placeNames[one.Place], Footnotes: one.Footnotes}
		if len(one.Before) > 0 {
			if wire.Before, err = pmdoc.EncodeBlocks(one.Before); err != nil {
				return nil, err
			}
		}
		given = append(given, wire)
	}
	var answer struct {
		Writings []struct {
			Kind, Reason, Markdown, Misread, Unreadable string
			Starts                                      []int
			Offsets                                     []struct {
				ID, Type string
				From, To int
			}
			Same   bool
			Counts doctext.Counts
		}
	}
	if err := e.ask(ctx, map[string]any{"op": "write-runs", "runs": given}, &answer); err != nil {
		return nil, err
	}
	if len(answer.Writings) != len(runs) {
		return nil, fmt.Errorf("%w: %d writings of %d runs", doctext.ErrUnavailable, len(answer.Writings), len(runs))
	}
	out := make([]doctext.Writing, len(runs))
	for index, got := range answer.Writings {
		if got.Kind != "written" {
			out[index].Refused = wireError{pmdoc.ErrSchema, got.Reason}
			continue
		}
		out[index] = doctext.Writing{Markdown: got.Markdown, Starts: got.Starts, Same: got.Same, Counts: got.Counts}
		for _, offset := range got.Offsets {
			out[index].Offsets = append(out[index].Offsets, pmdoc.BlockOffset{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To})
		}
		if !got.Same {
			out[index].Refused = wireError{pmdoc.ErrMisreadRendering, got.Misread}
			if got.Unreadable != "" {
				out[index].Refused = wireError{pmdoc.ErrRenderingRefused, got.Unreadable}
			}
		}
	}
	return out, nil
}

func (e wireEditor) Places(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
	var answer []struct {
		Code      []text.CodeRange
		Links     []text.LinkRange
		Questions []pmdoc.QuestionBlock
		Answers   []pmdoc.AnswerSpan
		Decision  pmdoc.DecisionCard
	}
	if err := e.ask(ctx, map[string]any{"op": "find places", "pieces": wirePieces(pieces)}, &answer); err != nil {
		return nil, err
	}
	if len(answer) != len(pieces) {
		return nil, fmt.Errorf("%w: the places of %d of %d pieces", doctext.ErrUnavailable, len(answer), len(pieces))
	}
	out := make([]doctext.Places, len(pieces))
	for index, got := range answer {
		out[index] = doctext.Places(got)
	}
	return out, nil
}
