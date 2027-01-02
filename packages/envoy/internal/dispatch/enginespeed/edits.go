package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type edited struct {
	markdown string
	block    *pmdoc.Node
}

func (s *subject) goEdit(ch change, c *clock) edited {
	finder := s.valid.ForEdits()
	var labels []string
	var place pmdoc.Range
	c.stays("find", func() {
		labels = pmdoc.FootnoteDefinitionLabels(s.tree)
		var err error
		place, _, err = finder.EditQuoteFinder().FindSpelling(ch.find, nil)
		check(err)
	})
	var with *pmdoc.Node
	c.part("parse", func() {
		_, _, err := pmdoc.ParseFragmentReadingDefinitions(ch.with, false, pmdoc.NewWriteBudget(), s.tree)
		check(err)
		inline, err := pmdoc.ParseInlineReferring(ch.with, labels, pmdoc.NewWriteBudget())
		check(err)
		with = &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: inline}}}
	})
	var next *pmdoc.Node
	c.part("edit", func() {
		anchors, _ := s.valid.MarksCovering(place)
		pmdoc.AddMarks(with, anchors)
		var err error
		next, err = finder.Splice(place, with)
		check(err)
	})
	c.part("read back block", func() {
		back := pmdoc.ReadBackBlock(next.Children[ch.block])
		check(back.Read)
		check(back.Shape)
	})
	kept := pmdoc.ReadBacksOf(s.tree, s.rendered)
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
	for name, took := range got.Steps {
		c.parts["(in engine) "+name] += time.Duration(took * float64(time.Millisecond))
	}
	return got
}

func (s *subject) engineEdit(engine *mdengine.Engine, ch change, c *clock) edited {
	got := engineCall(engine, request{Op: "edit", Part: &part{Markdown: s.text(ch.block), Opens: ch.block == 0, Find: ch.find, With: ch.with}}, c)
	written := got.Parts[0]
	if !written.Same {
		panic("the engine's text does not read back as its block")
	}
	var out edited
	c.part("decode", func() { out.block = blocksOf(written.Content)[0] })
	c.part("splice", func() { out.markdown = s.withText(ch.block, written.Markdown) })
	return out
}

const opensMarks = "*_`[]<>~\\!&\n"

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
	if block.Type != "paragraph" {
		return piece{}, "no paragraph"
	}
	child := slices.IndexFunc(block.Children, func(node *pmdoc.Node) bool {
		return node.Type == "text" && len(node.Marks) == 0 && strings.Contains(node.Text, ch.find)
	})
	if child < 0 {
		return piece{}, "the old text stands in a mark"
	}
	text := block.Children[child].Text
	from := strings.Index(text, ch.find)
	to := from + len(ch.find)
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

func (s *subject) pieceEdit(engine *mdengine.Engine, ch change, c *clock) (edited, string) {
	markdown := s.text(ch.block)
	var p piece
	var why string
	c.part("find piece", func() { p, why = pieceOf(s.tree.Children[ch.block], markdown, ch) })
	if why != "" {
		return edited{}, why
	}
	const edge = "z"
	before, after := edge+" ", " "+edge
	if p.starts {
		before = ""
	}
	if p.ends {
		after = ""
	}
	got := engineCall(engine, request{Op: "edit", Part: &part{Markdown: before + p.text + after, Opens: ch.block == 0 && p.starts, Find: ch.find, With: ch.with}}, c)
	written := got.Parts[0]
	text, leads := strings.CutPrefix(written.Markdown, before)
	text, trails := strings.CutSuffix(text, after)
	if !written.Same || !leads || !trails || len(written.Content) != 1 {
		return edited{}, "the piece reads otherwise"
	}
	var out edited
	c.part("decode", func() {
		out.block = placed(s.tree.Children[ch.block], p, blocksOf(written.Content)[0], before, after)
	})
	if out.block == nil {
		return edited{}, "the piece is no one line of text"
	}
	c.part("splice", func() {
		start := s.tops[ch.block].from
		var whole strings.Builder
		whole.Grow(len(s.rendered.Markdown) + len(text))
		whole.WriteString(s.rendered.Markdown[:start+p.from])
		whole.WriteString(text)
		whole.WriteString(s.rendered.Markdown[start+p.to:])
		out.markdown = whole.String()
	})
	return out, ""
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

func describe(err error) string { return fmt.Sprint(err) }
