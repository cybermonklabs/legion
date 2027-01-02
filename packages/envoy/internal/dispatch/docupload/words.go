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

func (r *reader) readWords(ctx context.Context, stretches []*stretch) error {
	editor, answers := r.codec.Editor()
	if !answers {
		return nil
	}
	var asked []wordsAsked
	request := wordsRequest{Op: "upload stretches"}
	blocks := r.stored.Layout.Blocks()
	for _, top := range stretches {
		if top.to != top.from+1 {
			continue
		}
		byEditor := blocks[top.in.above+top.from].ByEditor
		top.leaves(func(s *stretch) {
			stored, next, ok := s.withinOneBlock()
			if !ok {
				return
			}
			a := wordsAsked{s: s, stored: stored, block: bare(s.in.blocks[s.from]), base: s.base(), first: len(request.Paragraphs)}
			paragraphs, ok := a.paragraphs(next, byEditor, definedOutside(next, r.notes))
			if !ok {
				return
			}
			asked = append(asked, a)
			request.Paragraphs = append(request.Paragraphs, paragraphs...)
			for _, one := range slices.Concat(paragraphs...) {
				r.size += len(one.Markdown) + len(one.Sent)
			}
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

const mostCuts = 16

type wordsAsked struct {
	s           *stretch
	stored      string
	block       *pmdoc.Node
	cuts        []blockcut.Cut
	base        int
	first, last int
}

func (a *wordsAsked) paragraphs(next string, byEditor []pmdoc.Bytes, notes []string) ([][]sentWords, bool) {
	parts := textparts.Words(a.stored, next)
	changed := make([]textparts.Range, len(parts))
	for index, part := range parts {
		changed[index] = part.Stored
	}
	own := make([]pmdoc.Bytes, len(byEditor))
	for index, part := range byEditor {
		own[index] = pmdoc.Bytes{From: part.From - a.base, To: part.To - a.base}
	}
	cuts, ok := blockcut.OfUpload(a.block, a.stored, blockcut.EveryEscape(a.stored, own, func(paragraph textparts.Range) int {
		return grewIn(paragraph, parts)
	}), changed)
	if !ok || len(cuts) > mostCuts || slices.ContainsFunc(cuts, func(cut blockcut.Cut) bool { return cut.Starts && cut.Ends && !cut.Nested }) {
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
			Inside: insideParagraph{Starts: cut.Starts, Ends: cut.Ends, Nested: cut.Nested, Cell: cut.Cell, Marks: cut.Marks},
		})
	}
	a.last = a.first + len(out)
	return out, true
}

func grewIn(paragraph textparts.Range, parts []textparts.Part) int {
	grew := 0
	for _, part := range parts {
		if part.Stored.Start >= paragraph.Start && part.Stored.End <= paragraph.End {
			grew += part.New.End - part.New.Start - (part.Stored.End - part.Stored.Start)
		}
	}
	return grew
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
	if s.to != s.from+1 || !l.ofBlocks() {
		return "", "", false
	}
	place := l.places[s.from]
	if place.End-place.Start < blockcut.Large {
		return "", "", false
	}
	stored = l.text[place.Start:place.End]
	next, ok = strings.CutSuffix(s.text, l.text[place.End:l.start(s.to)])
	return stored, next, ok && place.Start == l.start(s.from) && strings.Trim(next, "\n") == next && next != ""
}

func (s *stretch) base() int {
	if s.outer == nil {
		return 0
	}
	return s.in.base + s.in.places[s.from].Start
}

func (a *wordsAsked) take(written []writtenWords) {
	texts := make([]string, len(written))
	for index, one := range written {
		texts[index] = one.Markdown
	}
	if len(written) != len(a.cuts) || !blockcut.StayLong(a.stored, a.cuts, texts) {
		return
	}
	s, block := a.s, a.block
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
		within := doctext.Within{From: a.base + cut.Text.Start, To: a.base + cut.Text.End}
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
