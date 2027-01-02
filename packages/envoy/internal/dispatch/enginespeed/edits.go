package main

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type edited struct {
	markdown string
	block    *pmdoc.Node
}

func (s *subject) goEdits(changes []change, c *clock) (string, *pmdoc.Node) {
	valid := s.valid.ForEdits()
	labels := pmdoc.FootnoteDefinitionLabels(s.tree)
	kept := pmdoc.ReadBacksOf(s.tree, s.rendered)
	next := s.tree
	for _, ch := range changes {
		var place pmdoc.Range
		c.stays("find", func() {
			var err error
			place, _, err = valid.EditQuoteFinder().FindSpelling(ch.find, nil)
			check(err)
		})
		var with *pmdoc.Node
		c.part("parse", func() {
			_, _, err := pmdoc.ParseFragmentReadingDefinitions(ch.with, false, pmdoc.NewWriteBudget(), next)
			check(err)
			inline, err := pmdoc.ParseInlineReferring(ch.with, labels, pmdoc.NewWriteBudget())
			check(err)
			with = &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: inline}}}
		})
		before := next
		c.part("edit", func() {
			anchors, _ := valid.MarksCovering(place)
			pmdoc.AddMarks(with, anchors)
			var err error
			next, err = valid.Splice(place, with)
			check(err)
		})
		c.part("read back block", func() {
			was, is := pmdoc.ReadBackBlockPair(before.Children[ch.block], next.Children[ch.block], pmdoc.ReadBackBlock)
			for _, err := range []error{was.Read, was.Shape, is.Read, is.Shape} {
				check(err)
			}
		})
		c.stays("validate", func() {
			var err error
			valid, err = valid.Edited(next, "EncodeTokenJSON")
			check(err)
		})
	}
	return s.goText(next, kept, c), next
}

func (s *subject) goFinish(next *pmdoc.Node, changed []int, kept *pmdoc.WrittenReadBack, c *clock) {
	c.part("read back block", func() {
		for _, block := range changed {
			was, is := pmdoc.ReadBackBlockPair(s.tree.Children[block], next.Children[block], pmdoc.ReadBackBlock)
			for _, err := range []error{was.Read, was.Shape, is.Read, is.Shape} {
				check(err)
			}
		}
	})
	s.goText(next, kept, c)
}

func (s *subject) goText(next *pmdoc.Node, kept *pmdoc.WrittenReadBack, c *clock) string {
	var markdown string
	var layout *pmdoc.Layout
	var runs []pmdoc.BlockRun
	c.part("write", func() {
		runs = s.rendered.RunsTo(next)
		blocks := func(tree *pmdoc.Node) func(int) (*pmdoc.Node, error) {
			return func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil }
		}
		var ok bool
		markdown, _, layout, ok = s.rendered.Layout.Splice(s.rendered.Markdown, s.rendered.Offsets, runs, blocks(next), blocks(s.tree))
		if !ok {
			var err error
			markdown, _, layout, err = pmdoc.RenderWithLayout(next)
			check(err)
			c.count("whole write")
		}
	})
	c.part("read back text", func() {
		if s.rendered.ReadChanges(next, markdown, layout, runs, kept).Known() {
			return
		}
		c.count("whole read back")
		pmdoc.MeasureRendering(next, markdown, kept)
		verdict, err := pmdoc.RefuseMisreadStored(s.tree, s.rendered.Markdown, next, markdown, kept)
		check(err)
		check(verdict.Refusal)
	})
	return markdown
}

func (s *subject) goEdit(ch change, c *clock) edited {
	markdown, next := s.goEdits([]change{ch}, c)
	return edited{markdown, next.Children[ch.block]}
}

func engineCall(engine *mdengine.Engine, r request, c *clock) answer {
	var encoded []byte
	c.part("request", func() { encoded = encodeRequest(r) })
	var text string
	c.part("engine", func() {
		var err error
		text, err = engine.Call(context.Background(), encoded)
		check(err)
	})
	var got answer
	c.part("decode", func() {
		var err error
		got, err = decodeAnswer(text)
		check(err)
	})
	c.steps(got.Steps)
	return got
}

func (s *subject) changeOf(ch change, uncut bool) changedBlock {
	block := s.tree.Children[ch.block]
	position := 1
	for _, child := range block.Children {
		if at := strings.Index(child.Text, ch.find); at >= 0 && len(child.Marks) == 0 {
			from := position + units(child.Text[:at])
			return changedBlock{Changes: []oneChange{{from, from + units(ch.find), ch.with}}, uncut: uncut}
		}
		position += sizeOf(child)
	}
	panic("the text to find stands in no plain run")
}

// blockEdits has the engine change one block for each change, in one call of each instance.
func (s *subject) blockEdits(engine *mdengine.Engine, shares int, uncut bool, batch []change, c *clock) (string, []*pmdoc.Node, int) {
	var given []blockGiven
	c.stays("find", func() {
		for _, ch := range batch {
			given = append(given, blockGiven{block: s.tree.Children[ch.block], text: s.text(ch.block), change: s.changeOf(ch, uncut)})
		}
	})
	written, err := changeBlocks(engine, "edit blocks", shares, given, c)
	check(err)
	pieces := 0
	blocks := make([]*pmdoc.Node, len(batch))
	var out strings.Builder
	c.part("splice", func() {
		out.Grow(len(s.rendered.Markdown) + 1024)
		at := 0
		for index, ch := range batch {
			blocks[index] = written[index].block
			if written[index].cut {
				pieces++
			}
			out.WriteString(s.rendered.Markdown[at:s.tops[ch.block].from])
			out.WriteString(written[index].text)
			at = s.tops[ch.block].to
		}
		out.WriteString(s.rendered.Markdown[at:])
	})
	return out.String(), blocks, pieces
}
