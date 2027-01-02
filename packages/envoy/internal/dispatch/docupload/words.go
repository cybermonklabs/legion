package docupload

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	textunits "github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

type wordsRequest struct {
	Op     string       `json:"op"`
	Blocks []wordsBlock `json:"blocks"`
}

type wordsBlock struct {
	Block     json.RawMessage `json:"block"`
	Markdown  string          `json:"markdown"`
	Changes   []wordsChange   `json:"changes"`
	Footnotes []string        `json:"footnotes,omitempty"`
	PieceOnly bool            `json:"pieceOnly"`
	Inside    *insideBlock    `json:"inside,omitempty"`
}

type insideBlock struct {
	Starts bool `json:"starts"`
	Ends   bool `json:"ends"`
	Nested bool `json:"nested"`
}

type wordsChange struct {
	From int    `json:"from"`
	To   int    `json:"to"`
	With string `json:"with"`
}

type wordsAnswer struct {
	Parts []wordsPart `json:"parts"`
}

type wordsPart struct {
	Same   bool         `json:"same"`
	Pieces []wordsPiece `json:"pieces"`
}

type wordsPiece struct {
	Start    int               `json:"start"`
	Inner    pmdoc.Range       `json:"inner"`
	Written  pmdoc.Range       `json:"written"`
	Markdown string            `json:"markdown"`
	Content  []json.RawMessage `json:"content"`
	Counts   struct {
		Before doctext.Counts `json:"before"`
		After  doctext.Counts `json:"after"`
	} `json:"counts"`
}

func (r reader) readWords(ctx context.Context, stretches []*stretch) error {
	editor, answers := r.codec.Editor()
	if !answers {
		return nil
	}
	var asked []wordsAsked
	request := wordsRequest{Op: "upload blocks"}
	for _, top := range stretches {
		top.leaves(func(s *stretch) {
			stored, next, ok := s.withinOneBlock()
			if !ok {
				return
			}
			a := wordsAsked{s: s, stored: stored, block: bare(s.in.blocks[s.from]), first: len(request.Blocks)}
			blocks, err := a.blocks(next, definedOutside(next, r.notes))
			if err != nil {
				return
			}
			asked = append(asked, a)
			request.Blocks = append(request.Blocks, blocks...)
		})
	}
	if len(asked) == 0 {
		return nil
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		return err
	}
	answered, err := editor.Edit(ctx, encoded)
	if err != nil {
		return err
	}
	var answer wordsAnswer
	if err := json.Unmarshal(answered, &answer); err != nil {
		return err
	}
	for _, a := range asked {
		if last := a.first + max(1, len(a.cuts)); last <= len(answer.Parts) {
			a.take(answer.Parts[a.first:last])
		}
	}
	return nil
}

type wordsAsked struct {
	s      *stretch
	stored string
	block  *pmdoc.Node
	cuts   []blockcut.Cut
	first  int
}

func (a *wordsAsked) blocks(next string, notes []string) ([]wordsBlock, error) {
	parts := textparts.Words(a.stored, next)
	changed := make([]textparts.Range, len(parts))
	for index, part := range parts {
		changed[index] = part.Stored
	}
	cuts, ok := blockcut.OfUpload(a.block, a.stored, changed)
	if !ok {
		block, err := pmdoc.ValidDocument{}.BlockJSON(a.block)
		return []wordsBlock{{Block: block, Markdown: a.stored, Changes: inUnits(a.stored, next, parts), Footnotes: notes, PieceOnly: true}}, err
	}
	a.cuts = cuts
	out := make([]wordsBlock, len(cuts))
	for index, cut := range cuts {
		block, err := pmdoc.ValidDocument{}.BlockJSON(cut.Content)
		if err != nil {
			return nil, err
		}
		own := slices.Clone(parts[cut.First:cut.Last])
		for at := range own {
			own[at].Stored.Start -= cut.Text.Start
			own[at].Stored.End -= cut.Text.Start
		}
		markdown := a.stored[cut.Text.Start:cut.Text.End]
		out[index] = wordsBlock{
			Block: block, Markdown: markdown, Changes: inUnits(markdown, next, own), Footnotes: notes, PieceOnly: true,
			Inside: &insideBlock{Starts: cut.Starts, Ends: cut.Ends, Nested: cut.Nested},
		}
	}
	return out, nil
}

func (a *wordsAsked) take(answers []wordsPart) {
	var pieces []wordsPiece
	places := bytesOf(a.stored)
	for index, answer := range answers {
		if !answer.Same || a.cuts != nil && len(answer.Pieces) != 1 {
			return
		}
		for _, piece := range answer.Pieces {
			if a.cuts == nil {
				piece.Written = pmdoc.Range{From: places(piece.Written.From), To: places(piece.Written.To)}
			} else {
				cut := a.cuts[index]
				within := bytesOf(a.stored[cut.Text.Start:cut.Text.End])
				piece.Start = cut.Start
				piece.Inner = pmdoc.Range{From: cut.Inner.From + piece.Inner.From, To: cut.Inner.From + piece.Inner.To}
				piece.Written = pmdoc.Range{From: cut.Text.Start + within(piece.Written.From), To: cut.Text.Start + within(piece.Written.To)}
			}
			pieces = append(pieces, piece)
		}
	}
	a.s.takeWords(a.block, pieces)
}

func (s *stretch) withinOneBlock() (stored, next string, ok bool) {
	l := s.in
	if s.to != s.from+1 || l.table != nil || !l.large(s.from) {
		return "", "", false
	}
	place := l.places[s.from]
	stored = l.text[place.Start:place.End]
	next, ok = strings.CutSuffix(s.text, l.text[place.End:l.start(s.to)])
	return stored, next, ok && place.Start == l.start(s.from) && strings.Trim(next, "\n") == next && next != ""
}

func (s *stretch) takeWords(block *pmdoc.Node, pieces []wordsPiece) {
	words := make([]doctext.Change, len(pieces))
	base := 0
	if s.outer != nil {
		base = s.in.base + s.in.places[s.from].Start
	}
	for index := len(pieces) - 1; index >= 0; index-- {
		piece := pieces[index]
		content, err := inlineOf(piece.Content)
		if err != nil {
			return
		}
		if block, err = pmdoc.WithInline(block, piece.Start, piece.Inner, content); err != nil {
			return
		}
		within := doctext.Within{From: base + piece.Written.From, To: base + piece.Written.To}
		words[index] = doctext.Change{Inside: &within, Written: doctext.Writing{Markdown: piece.Markdown, Same: true}, Grew: grewBy(piece.Counts.Before, piece.Counts.After)}
	}
	if len(words) > 0 {
		s.read, s.words, s.blocks, s.written = true, words, []*pmdoc.Node{block}, doctext.Writing{Same: true}
	}
}

func inlineOf(content []json.RawMessage) ([]*pmdoc.Node, error) {
	if len(content) == 0 {
		return nil, nil
	}
	type node struct {
		Type    string            `json:"type"`
		Content []json.RawMessage `json:"content"`
	}
	paragraph, err := json.Marshal(node{"paragraph", content})
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(node{"doc", []json.RawMessage{paragraph}})
	if err != nil {
		return nil, err
	}
	doc, err := pmdoc.JSONTreeDecoder{}.FromJSON(encoded)
	if err != nil {
		return nil, err
	}
	return doc.Children[0].Children, nil
}

func inUnits(stored, next string, parts []textparts.Part) []wordsChange {
	out := make([]wordsChange, len(parts))
	at, unit := 0, 0
	units := func(place int) int {
		unit += textunits.Units16(stored[at:place])
		at = place
		return unit
	}
	for index, part := range parts {
		out[index].From = units(part.Stored.Start)
		out[index].To = units(part.Stored.End)
		out[index].With = next[part.New.Start:part.New.End]
	}
	return out
}

func bytesOf(text string) func(units int) int {
	if textunits.Units16(text) == len(text) {
		return func(units int) int { return units }
	}
	return func(units int) int {
		at := 0
		for units > 0 && at < len(text) {
			_, size := utf8.DecodeRuneInString(text[at:])
			units -= textunits.Units16(text[at : at+size])
			at += size
		}
		return at
	}
}
