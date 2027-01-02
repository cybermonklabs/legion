package main

import (
	"bufio"
	"io"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type version struct {
	Doc  int    `json:"doc"`
	Edit bool   `json:"edit"`
	Text string `json:"text"`
}

type blockChange struct {
	doc      int
	edit     bool
	was, is  *pmdoc.Node
	old, new string
	size     int
}

type history struct {
	doc                 int
	versions            int
	bytes               int
	same                int
	unread              int
	several             int
	sizes               []int
	changes             []blockChange
	take                func(ch blockChange, older *subject, block int)
	single, singleEdits int
	last                *subject
	lastEdit            bool
}

func subjectFrom(blocks []*pmdoc.Node, texts []string) *subject {
	s := &subject{tree: &pmdoc.Node{Type: "doc", Children: blocks}}
	var out strings.Builder
	for index, block := range texts {
		if index > 0 {
			out.WriteString("\n\n")
		}
		s.tops = append(s.tops, span{out.Len(), out.Len() + len(block)})
		out.WriteString(block)
	}
	out.WriteString("\n")
	s.rendered = &pmdoc.RenderedDocument{Tree: s.tree, Markdown: out.String()}
	s.index()
	return s
}

// add takes the next older version.
func (h *history) add(v version) {
	h.versions++
	h.bytes = max(h.bytes, len(v.Text))
	edit := h.lastEdit
	h.lastEdit = v.Edit
	if h.last == nil {
		got := goReader{}.read(v.Text, newClock())
		if got.err != nil {
			h.unread++
			return
		}
		h.last = subjectFrom(got.blocks, got.texts)
		return
	}
	got := h.last.uploadParts(goReader{}, v.Text, largeNeighbour, "", newClock())
	if got.err != nil {
		h.unread++
		h.last = nil
		return
	}
	next := subjectFrom(got.blocks, got.texts)
	held := map[*pmdoc.Node]int{}
	for index, block := range h.last.tree.Children {
		held[block] = index
	}
	type group struct{ old, new []int }
	var groups []group
	at := 0
	open := group{}
	flush := func(until int) {
		for ; at < until; at++ {
			open.old = append(open.old, at)
		}
		if len(open.old)+len(open.new) > 0 {
			groups = append(groups, open)
		}
		open = group{}
	}
	for index, block := range next.tree.Children {
		place, kept := held[block]
		if !kept && got.whole != "" && at < len(h.last.tree.Children) {
			for ahead := at; ahead < min(at+3, len(h.last.tree.Children)); ahead++ {
				if h.last.tree.Children[ahead].Equal(block) {
					place, kept = ahead, true
					next.tree.Children[index] = h.last.tree.Children[ahead]
					break
				}
			}
		}
		if kept && place >= at {
			flush(place)
			at = place + 1
			continue
		}
		open.new = append(open.new, index)
	}
	flush(len(h.last.tree.Children))
	switch {
	case len(groups) == 0:
		h.same++
	case len(groups) == 1 && len(groups[0].old) == 1 && len(groups[0].new) == 1:
		newer, older := groups[0].old[0], groups[0].new[0]
		ch := blockChange{
			doc: v.Doc, edit: edit, was: next.tree.Children[older], is: h.last.tree.Children[newer],
			old: strings.Clone(next.text(older)), new: strings.Clone(h.last.text(newer)), size: len(v.Text),
		}
		h.single++
		if edit {
			h.singleEdits++
		}
		h.take(ch, next, older)
	default:
		h.several++
	}
	h.last = next
}

func versionsOf(from io.Reader) func() (version, bool) {
	in := bufio.NewReaderSize(from, 1<<20)
	return func() (version, bool) {
		for {
			line, err := in.ReadBytes('\n')
			if len(line) > 1 {
				return decodeVersion(line), true
			}
			if err == io.EOF {
				return version{}, false
			}
			check(err)
		}
	}
}
