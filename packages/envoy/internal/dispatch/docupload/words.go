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
	Starts bool          `json:"starts"`
	Ends   bool          `json:"ends"`
	Nested bool          `json:"nested"`
	Seat   blockcut.Seat `json:"seat"`
	Marks  []string      `json:"marks"`
}

type wordsAnswer struct {
	Paragraphs [][]writtenWords `json:"paragraphs"`
}

type writtenWords struct {
	Line     json.RawMessage `json:"line"`
	Markdown string          `json:"markdown"`
	Links    bool            `json:"links"`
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
	for open := r.wordsIn(stretches); len(open) > 0; {
		var asked []*wordsAsked
		request := wordsRequest{Op: "upload stretches"}
		for _, a := range open {
			paragraphs, ok := a.paragraphs()
			if !ok {
				continue
			}
			a.first = len(request.Paragraphs)
			asked, request.Paragraphs = append(asked, a), append(request.Paragraphs, paragraphs...)
			r.size += sizeOfWords(paragraphs)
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
		open = nil
		for index, a := range asked {
			last := len(request.Paragraphs)
			if index+1 < len(asked) {
				last = asked[index+1].first
			}
			if a.take(slices.Concat(answer.Paragraphs[min(a.first, len(answer.Paragraphs)):min(last, len(answer.Paragraphs))]...)) {
				continue
			}
			if ends, ok := blockcut.Elsewhere(a.cuts, a.ends); ok {
				a.ends, open = ends, append(open, a)
			}
		}
	}
	return nil
}

func sizeOfWords(paragraphs [][]sentWords) (size int) {
	for _, one := range slices.Concat(paragraphs...) {
		size += len(one.Markdown) + len(one.Sent)
	}
	return size
}

const mostCuts = 16

type wordsAsked struct {
	s            *stretch
	stored, next string
	block        *pmdoc.Node
	byEditor     []pmdoc.Bytes
	notes        []string
	ends         blockcut.Ends
	cuts         []blockcut.Cut
	first        int
}

func (r *reader) wordsIn(stretches []*stretch) []*wordsAsked {
	var out []*wordsAsked
	blocks := r.stored.Layout.Blocks()
	for _, top := range stretches {
		if top.to != top.from+1 {
			continue
		}
		byEditor := blocks[top.in.above+top.from].ByEditor
		top.leaves(func(s *stretch) {
			stored, next, ok := s.withinOneBlock()
			if !ok || !blockcut.Smaller(stored, nil) {
				return
			}
			base := s.base()
			a := &wordsAsked{s: s, stored: stored, next: next, block: bare(s.in.blocks[s.from]), notes: definedOutside(next, r.notes)}
			for _, part := range byEditor {
				a.byEditor = append(a.byEditor, pmdoc.Bytes{From: part.From - base, To: part.To - base})
			}
			out = append(out, a)
		})
	}
	return out
}

func (a *wordsAsked) paragraphs() ([][]sentWords, bool) {
	parts := textparts.Words(a.stored, a.next)
	cuts, ok := blockcut.OfUpload(a.block, a.stored, a.next, blockcut.EveryEscape(a.stored, a.byEditor, func(paragraph textparts.Range) int {
		return grewIn(paragraph, parts)
	}), a.ends, parts)
	if !ok || len(cuts) > mostCuts || !blockcut.Smaller(a.stored, cuts) {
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
			Line: line, Markdown: a.stored[cut.Text.Start:cut.Text.End], Footnotes: a.notes, Sent: cut.Sent,
			Inside: insideParagraph{Starts: cut.Starts, Ends: cut.Ends, Nested: cut.Nested, Seat: cut.Seat, Marks: cut.Marks},
		})
	}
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

func (s *stretch) withinOneBlock() (stored, next string, ok bool) {
	l := s.in
	if s.to != s.from+1 || !l.ofBlocks() {
		return "", "", false
	}
	place := l.places[s.from]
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

func (a *wordsAsked) take(written []writtenWords) bool {
	texts := make([]string, len(written))
	for index, one := range written {
		texts[index] = one.Markdown
	}
	if len(written) != len(a.cuts) || !blockcut.StayLong(a.stored, a.cuts, texts) {
		return false
	}
	s, block, base := a.s, a.block, a.s.base()
	words := make([]doctext.Change, len(written))
	for index := len(written) - 1; index >= 0; index-- {
		cut, one := a.cuts[index], written[index]
		line, err := lineOf(one.Line)
		if err != nil {
			return false
		}
		if block, err = pmdoc.WithInline(block, cut.Start, cut.Inner, line.Children); err != nil {
			return false
		}
		within := doctext.Within{From: base + cut.Text.Start, To: base + cut.Text.End}
		s.links = s.links || one.Links
		words[index] = doctext.Change{Inside: &within, Written: &doctext.Writing{Markdown: one.Markdown, Same: true}, Grew: grewBy(one.Counts.Before, one.Counts.After)}
	}
	s.read, s.words, s.blocks, s.sent = true, words, []*pmdoc.Node{block}, []int{0}
	s.written = &doctext.Writing{Markdown: a.with(texts), Starts: []int{0}, Same: true}
	return true
}

func (a *wordsAsked) with(texts []string) string {
	var out strings.Builder
	at := 0
	for index, cut := range a.cuts {
		out.WriteString(a.stored[at:cut.Text.Start])
		out.WriteString(texts[index])
		at = cut.Text.End
	}
	out.WriteString(a.stored[at:])
	return out.String()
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
