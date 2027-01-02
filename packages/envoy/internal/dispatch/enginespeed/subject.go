package main

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type span struct{ from, to int }

type subject struct {
	tree     *pmdoc.Node
	valid    pmdoc.ValidDocument
	rendered *pmdoc.RenderedDocument
	tops     []span
	topLines []span
	lines    []int
	notes    []string
	within   bool
}

func (s *subject) text(block int) string {
	return s.rendered.Markdown[s.tops[block].from:s.tops[block].to]
}

func newSubject(markdown string) *subject {
	tree, err := pmdoc.Parse(markdown)
	check(err)
	s := &subject{tree: tree}
	s.valid, err = pmdoc.ValidateDocument(tree, "EncodeTokenJSON")
	check(err)
	rendering, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	check(err)
	kept := &pmdoc.WrittenReadBack{}
	pmdoc.MeasureRendering(tree, rendering, kept)
	verdict, err := pmdoc.RefuseMisreadStored(nil, "", tree, rendering, kept)
	check(err)
	check(verdict.Refusal)
	s.rendered = &pmdoc.RenderedDocument{Tree: tree, Markdown: rendering, Offsets: offsets, Layout: layout.WithReading(verdict.Reading), Schema: pmdoc.ServedSchema()}
	at := make(map[string]span, len(offsets))
	for _, offset := range offsets {
		at[offset.ID] = span{offset.From, offset.To}
	}
	for _, block := range tree.Children {
		place := at[block.ID()]
		for place.to > place.from && rendering[place.to-1] == '\n' {
			place.to--
		}
		s.tops = append(s.tops, place)
	}
	s.index()
	return s
}

type change struct {
	block      int
	find, with string
}

func (s *subject) withText(block int, text string) string {
	var out strings.Builder
	out.Grow(len(s.rendered.Markdown) + len(text))
	out.WriteString(s.rendered.Markdown[:s.tops[block].from])
	out.WriteString(text)
	out.WriteString(s.rendered.Markdown[s.tops[block].to:])
	return out.String()
}

func (s *subject) index() {
	s.lines = lineStarts(s.rendered.Markdown)
	s.notes = pmdoc.FootnoteDefinitionLabels(s.tree)
	line := 0
	for _, top := range s.tops {
		for line+1 < len(s.lines) && s.lines[line+1] <= top.from {
			line++
		}
		first := line
		for line+1 < len(s.lines) && s.lines[line+1] <= top.to {
			line++
		}
		s.topLines = append(s.topLines, span{first, line + 1})
	}
}
