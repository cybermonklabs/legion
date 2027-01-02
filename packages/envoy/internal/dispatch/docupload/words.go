package docupload

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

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
}

type wordsChange struct {
	From int    `json:"from"`
	To   int    `json:"to"`
	With string `json:"with"`
}

type wordsAnswer struct {
	Parts []struct {
		Same   bool         `json:"same"`
		Pieces []wordsPiece `json:"pieces"`
	} `json:"parts"`
}

// wordsPiece is some words of one textblock, read and written by themselves. Start is the place of
// the textblock's first inline node, Inner the range of its content, and Written the range of the
// block's Markdown that the piece replaces. All three count UTF-16 units.
type wordsPiece struct {
	Start    int               `json:"start"`
	Inner    pmdoc.Range       `json:"inner"`
	Written  pmdoc.Range       `json:"written"`
	Markdown string            `json:"markdown"`
	Content  []json.RawMessage `json:"content"`
}

// readWords reads the stretches that change some words of one large block with the words around
// them. A stretch that it cannot answer stays unread.
func (r reader) readWords(ctx context.Context, stretches []*stretch) error {
	editor, answers := r.codec.Editor()
	if !answers {
		return nil
	}
	var asked []*stretch
	request := wordsRequest{Op: "upload blocks"}
	for _, top := range stretches {
		top.leaves(func(s *stretch) {
			stored, next, ok := s.withinOneBlock()
			if !ok {
				return
			}
			block, err := pmdoc.ValidDocument{}.BlockJSON(bare(s.in.blocks[s.from]))
			if err != nil {
				return
			}
			asked = append(asked, s)
			request.Blocks = append(request.Blocks, wordsBlock{
				Block: block, Markdown: stored, Changes: inUnits(stored, next), Footnotes: definedOutside(next, r.notes), PieceOnly: true,
			})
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
	for index, s := range asked {
		if index < len(answer.Parts) && answer.Parts[index].Same {
			s.takeWords(answer.Parts[index].Pieces)
		}
	}
	return nil
}

// withinOneBlock answers the stored and the new text of the large block that s changes, where no
// line around the block changes.
func (s *stretch) withinOneBlock() (stored, next string, ok bool) {
	l := s.in
	if s.to != s.from+1 || l.table != nil || !l.lettered(s.from) {
		return "", "", false
	}
	place := l.places[s.from]
	stored = l.text[place.Start:place.End]
	next, ok = strings.CutSuffix(s.text, l.text[place.End:l.start(s.to)])
	return stored, next, ok && place.Start == l.start(s.from) && strings.Trim(next, "\n") == next && next != ""
}

func (s *stretch) takeWords(pieces []wordsPiece) {
	l := s.in
	place := l.places[s.from]
	stored := l.text[place.Start:place.End]
	block := bare(l.blocks[s.from])
	words := make([]doctext.Change, len(pieces))
	places, base := bytesOf(stored), 0
	if s.outer != nil {
		base = l.base + place.Start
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
		within := doctext.Within{From: base + places(piece.Written.From), To: base + places(piece.Written.To)}
		words[index] = doctext.Change{Inside: &within, Written: doctext.Writing{Markdown: piece.Markdown, Same: true}}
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

func inUnits(stored, next string) []wordsChange {
	parts := textparts.Words(stored, next)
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

// bytesOf answers the byte of text at which a number of UTF-16 units ends.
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
