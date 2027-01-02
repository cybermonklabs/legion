package docupload

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

type wordsRequest struct {
	Op         string        `json:"op"`
	Paragraphs [][]sentWords `json:"paragraphs"`
}

type sentWords struct {
	Line      json.RawMessage `json:"line"`
	Markdown  string          `json:"markdown"`
	Inside    insideParagraph `json:"inside"`
	Footnotes []string        `json:"footnotes,omitempty"`
	Sent      string          `json:"sent"`
}

type insideParagraph struct {
	Starts bool     `json:"starts"`
	Ends   bool     `json:"ends"`
	Nested bool     `json:"nested"`
	Cell   bool     `json:"cell"`
	Signs  []string `json:"signs"`
	Marks  []string `json:"marks"`
}

type wordsAnswer struct {
	Paragraphs [][]writtenWords `json:"paragraphs"`
}

type writtenWords struct {
	Line     json.RawMessage `json:"line"`
	Markdown string          `json:"markdown"`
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
	request := wordsRequest{Op: "upload stretches"}
	blocks := r.stored.Layout.Blocks()
	for _, top := range stretches {
		if block := blocks[top.from:top.to]; len(block) != 1 || !block[0].ByEditor || block[0].To-block[0].From < blockcut.Large {
			continue
		}
		top.leaves(func(s *stretch) {
			stored, next, ok := s.withinOneBlock()
			if !ok {
				return
			}
			a := wordsAsked{s: s, stored: stored, block: bare(s.in.blocks[s.from]), first: len(request.Paragraphs)}
			paragraphs, ok := a.paragraphs(next, definedOutside(next, r.notes))
			if !ok {
				return
			}
			asked = append(asked, a)
			request.Paragraphs = append(request.Paragraphs, paragraphs...)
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
		if a.first <= len(answer.Paragraphs) {
			a.take(slices.Concat(answer.Paragraphs[a.first:min(a.last, len(answer.Paragraphs))]...))
		}
	}
	return nil
}

type wordsAsked struct {
	s           *stretch
	stored      string
	block       *pmdoc.Node
	cuts        []blockcut.Cut
	first, last int
}

func (a *wordsAsked) paragraphs(next string, notes []string) ([][]sentWords, bool) {
	parts := textparts.Words(a.stored, next)
	changed := make([]textparts.Range, len(parts))
	for index, part := range parts {
		changed[index] = part.Stored
	}
	cuts, ok := blockcut.OfUpload(a.block, a.stored, changed)
	if !ok {
		return nil, false
	}
	a.cuts = cuts
	var out [][]sentWords
	for index, cut := range cuts {
		line, err := pmdoc.ValidDocument{}.BlockJSON(cut.Content)
		if err != nil {
			return nil, false
		}
		if index == 0 || cuts[index-1].Start != cut.Start {
			out = append(out, nil)
		}
		last := len(out) - 1
		out[last] = append(out[last], sentWords{
			Line: line, Markdown: a.stored[cut.Text.Start:cut.Text.End], Footnotes: notes,
			Sent:   withParts(a.stored, next, cut.Text, parts[cut.First:cut.Last]),
			Inside: insideParagraph{Starts: cut.Starts, Ends: cut.Ends, Nested: cut.Nested, Cell: cut.Cell, Signs: cut.Signs, Marks: cut.Marks},
		})
	}
	a.last = a.first + len(out)
	return out, true
}

func withParts(stored, next string, within textparts.Range, parts []textparts.Part) string {
	var out strings.Builder
	at := within.Start
	for _, part := range parts {
		out.WriteString(stored[at:part.Stored.Start])
		out.WriteString(next[part.New.Start:part.New.End])
		at = part.Stored.End
	}
	out.WriteString(stored[at:within.End])
	return out.String()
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

func (a *wordsAsked) take(written []writtenWords) {
	if len(written) != len(a.cuts) {
		return
	}
	s, block := a.s, a.block
	base := 0
	if s.outer != nil {
		base = s.in.base + s.in.places[s.from].Start
	}
	words := make([]doctext.Change, len(written))
	for index := len(written) - 1; index >= 0; index-- {
		cut, one := a.cuts[index], written[index]
		line, err := lineOf(one.Line)
		if err != nil {
			return
		}
		if block, err = pmdoc.WithInline(block, cut.Start, cut.Inner, line.Children); err != nil {
			return
		}
		within := doctext.Within{From: base + cut.Text.Start, To: base + cut.Text.End}
		words[index] = doctext.Change{Inside: &within, Written: &doctext.Writing{Markdown: one.Markdown, Same: true}, Grew: grewBy(one.Counts.Before, one.Counts.After)}
	}
	s.read, s.words, s.blocks, s.written = true, words, []*pmdoc.Node{block}, &doctext.Writing{Same: true}
}

func lineOf(encoded json.RawMessage) (*pmdoc.Node, error) {
	doc, err := json.Marshal(struct {
		Type    string            `json:"type"`
		Content []json.RawMessage `json:"content"`
	}{"doc", []json.RawMessage{encoded}})
	if err != nil {
		return nil, err
	}
	tree, err := pmdoc.JSONTreeDecoder{}.FromJSON(doc)
	if err != nil {
		return nil, err
	}
	return tree.Children[0], nil
}
