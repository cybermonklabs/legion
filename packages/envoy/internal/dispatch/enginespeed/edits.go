package main

import (
	"context"
	"slices"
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
	return markdown, next
}

func (s *subject) goEdit(ch change, c *clock) edited {
	markdown, next := s.goEdits([]change{ch}, c)
	return edited{markdown, next.Children[ch.block]}
}

func engineCall(engine *mdengine.Engine, r request, c *clock) answer {
	var encoded []byte
	c.part("request", func() { encoded = encode(r) })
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

func (s *subject) engineEdit(engine *mdengine.Engine, ch change, c *clock) edited {
	got := engineCall(engine, request{Op: "edit", Parts: []part{{Markdown: s.text(ch.block), Opens: ch.block == 0, Find: ch.find, With: ch.with}}}, c)
	written := got.Parts[0]
	if !written.Same {
		panic("the engine's text does not read back as its block")
	}
	var out edited
	c.part("decode", func() { out.block = blocksOf(written.Content)[0] })
	c.part("splice", func() { out.markdown = s.withText(ch.block, written.Markdown) })
	return out
}

const opensMarks = "*_`[]<~\\!\n"

type piece struct {
	text     string
	from, to int
	child    int
	starts   bool
	ends     bool
}

func pieceOf(block *pmdoc.Node, markdown string, ch change) (piece, string) {
	if strings.ContainsAny(ch.with, opensMarks) {
		return piece{}, "the new text holds a character of a mark"
	}
	return pieceAround(block, markdown, ch.find)
}

func pieceAround(block *pmdoc.Node, markdown, find string) (piece, string) {
	if block.Type != "paragraph" {
		return piece{}, "no paragraph"
	}
	child := slices.IndexFunc(block.Children, func(node *pmdoc.Node) bool {
		return node.Type == "text" && len(node.Marks) == 0 && strings.Contains(node.Text, find)
	})
	if child < 0 {
		return piece{}, "the old text stands in a mark"
	}
	text := block.Children[child].Text
	from := strings.Index(text, find)
	to := from + len(find)
	for {
		p := piece{child: child}
		if left := strings.LastIndexByte(text[:from], ' '); left >= 0 {
			from = left + 1
		} else if child == 0 {
			from, p.starts = 0, true
		} else {
			return piece{}, "no space outside a mark before it"
		}
		if right := strings.IndexByte(text[to:], ' '); right >= 0 {
			to += right
		} else if child == len(block.Children)-1 {
			to, p.ends = len(text), true
		} else {
			return piece{}, "no space outside a mark after it"
		}
		p.text = text[from:to]
		if strings.ContainsAny(p.text, opensMarks) {
			return piece{}, "the old text holds a character of a mark"
		}
		key := p.text
		if !p.starts {
			key = " " + key
		}
		if !p.ends {
			key += " "
		}
		at := strings.Index(markdown, key)
		if p.starts && at > 0 {
			at = -1
		}
		if p.ends && at >= 0 && at+len(key) != len(markdown) {
			at = -1
		}
		if at < 0 {
			return piece{}, "the old text is written otherwise"
		}
		if strings.LastIndex(markdown, key) == at {
			p.from = at + len(key) - len(p.text)
			if !p.ends {
				p.from--
			}
			p.to = p.from + len(p.text)
			return p, ""
		}
		if p.starts && p.ends {
			return piece{}, "the old text stands in it two times"
		}
		if !p.starts {
			from--
		}
		if !p.ends {
			to++
		}
	}
}

func edges(p piece) (before, after string) {
	if !p.starts {
		before = "z "
	}
	if !p.ends {
		after = " z"
	}
	return before, after
}

func (s *subject) pieceEdits(engine *mdengine.Engine, batch []change, c *clock) (string, []*pmdoc.Node, []string) {
	pieces := make([]piece, len(batch))
	whole := make([]string, len(batch))
	c.part("find piece", func() {
		for index, ch := range batch {
			pieces[index], whole[index] = pieceOf(s.tree.Children[ch.block], s.text(ch.block), ch)
		}
	})
	r := request{Op: "edit"}
	for index, ch := range batch {
		given := part{Markdown: s.text(ch.block), Opens: ch.block == 0, Find: ch.find, With: ch.with}
		if whole[index] == "" {
			before, after := edges(pieces[index])
			given.Markdown, given.Opens = before+pieces[index].text+after, ch.block == 0 && pieces[index].starts
		}
		r.Parts = append(r.Parts, given)
	}
	got := engineCall(engine, r, c)
	blocks := make([]*pmdoc.Node, len(batch))
	c.part("decode", func() {
		for index, ch := range batch {
			if !got.Parts[index].Same {
				panic("the engine's text does not read back as its block")
			}
			read := blocksOf(got.Parts[index].Content)[0]
			if whole[index] == "" {
				before, after := edges(pieces[index])
				read = placed(s.tree.Children[ch.block], pieces[index], read, before, after)
				if read == nil {
					panic("the piece is no one line of text")
				}
			}
			blocks[index] = read
		}
	})
	var markdown string
	c.part("splice", func() {
		var out strings.Builder
		out.Grow(len(s.rendered.Markdown) + 1024)
		at := 0
		for index, ch := range batch {
			from, to, text := s.tops[ch.block].from, s.tops[ch.block].to, got.Parts[index].Markdown
			if whole[index] == "" {
				p := pieces[index]
				before, after := edges(p)
				from, to = from+p.from, from+p.to
				text = text[len(before) : len(text)-len(after)]
			}
			out.WriteString(s.rendered.Markdown[at:from])
			out.WriteString(text)
			at = to
		}
		out.WriteString(s.rendered.Markdown[at:])
		markdown = out.String()
	})
	return markdown, blocks, whole
}

func (s *subject) pieceEdit(engine *mdengine.Engine, ch change, c *clock) (edited, string) {
	markdown, blocks, whole := s.pieceEdits(engine, []change{ch}, c)
	return edited{markdown, blocks[0]}, whole[0]
}

func placed(block *pmdoc.Node, p piece, read *pmdoc.Node, before, after string) *pmdoc.Node {
	if read.Type != "paragraph" || len(read.Children) == 0 {
		return nil
	}
	held := block.Children[p.child]
	at := strings.Index(held.Text, p.text)
	if !p.starts {
		at = strings.Index(held.Text, " "+p.text) + 1
	}
	inner := slices.Clone(read.Children)
	first, last := *inner[0], *inner[len(inner)-1]
	if first.Type != "text" || last.Type != "text" {
		return nil
	}
	lead, tail := held.Text[:at], held.Text[at+len(p.text):]
	if len(inner) == 1 {
		first.Text = lead + strings.TrimSuffix(strings.TrimPrefix(first.Text, before), after) + tail
		inner[0] = &first
	} else {
		first.Text = lead + strings.TrimPrefix(first.Text, before)
		last.Text = strings.TrimSuffix(last.Text, after) + tail
		inner[0], inner[len(inner)-1] = &first, &last
	}
	out := *block
	out.Children = slices.Concat(block.Children[:p.child], inner, block.Children[p.child+1:])
	return &out
}
